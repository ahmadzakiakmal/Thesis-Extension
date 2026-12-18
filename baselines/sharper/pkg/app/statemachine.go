package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// AppRequest represents a deterministic client service request matching layer-2 HTTP handlers.
type AppRequest struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Body   string `json:"body"`
}

// AppResponse represents the deterministic HTTP-compatible response produced by all replicas.
type AppResponse struct {
	StatusCode int    `json:"status_code"`
	Body       string `json:"body"`
}

// ExecutionContext provides deterministic consensus metadata so all replicas produce
// identical IDs, hashes, timestamps, and responses for 2f+1 client reply matching.
type ExecutionContext struct {
	View              uint64
	Seq               uint64 // shared deterministic request sequence, from the initiator shard
	LogSeq            uint64 // local shard slot used by this replica's ledger
	ShardID           int
	TargetShards      []int
	SeqVector         []uint64
	ClientID          string
	ReqID             string
	TimestampUnixNano int64
}

// StateMachine executes the exact logistics/supply-chain workflow state transitions
// from layer-2/srvreg/handlers.go deterministically on top of Store.
type StateMachine struct {
	store *Store
}

// NewStateMachine constructs a StateMachine backed by store.
func NewStateMachine(store *Store) *StateMachine {
	return &StateMachine{store: store}
}

// Store returns the underlying bbolt Store (e.g. for storage metric queries).
func (sm *StateMachine) Store() *Store {
	return sm.store
}

// Execute applies req against the bbolt store deterministically for ctx.
func (sm *StateMachine) Execute(ctx ExecutionContext, req AppRequest) AppResponse {
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	path := strings.TrimSpace(req.Path)

	var resp AppResponse
	var sessionID string

	switch {
	case method == http.MethodGet && path == "/info":
		resp = sm.handleInfo()
	case method == http.MethodPost && path == "/session/start":
		resp, sessionID = sm.handleCreateSession(ctx, req.Body)
	case (method == http.MethodPost || method == http.MethodGet) && matchSessionAction(path, "scan"):
		sessionID = extractSessionID(path)
		resp = sm.handleScanPackage(ctx, sessionID, req.Body)
	case method == http.MethodPost && matchSessionAction(path, "validate"):
		sessionID = extractSessionID(path)
		resp = sm.handleValidatePackage(ctx, sessionID, req.Body)
	case method == http.MethodPost && matchSessionAction(path, "qc"):
		sessionID = extractSessionID(path)
		resp = sm.handleQualityCheck(ctx, sessionID, req.Body)
	case method == http.MethodPost && matchSessionAction(path, "label"):
		sessionID = extractSessionID(path)
		resp = sm.handleLabelPackage(ctx, sessionID, req.Body)
	case method == http.MethodPost && matchSessionAction(path, "commit"):
		sessionID = extractSessionID(path)
		resp = sm.handleCommitSession(ctx, sessionID)
	case method == http.MethodGet && matchSessionGet(path):
		sessionID = extractSessionID(path)
		resp = sm.handleGetSession(sessionID)
	default:
		resp = errorResponse(http.StatusNotFound, fmt.Sprintf("Service not found for %s %s", method, path))
	}

	// Record ordered tx log entry for every consensus-ordered request (if not already persisted by handler).
	txHash := deterministicHash(fmt.Sprintf("%s|%s|%d|%s", ctx.ClientID, ctx.ReqID, ctx.Seq, path))
	entry := &TxLogEntry{
		Seq:        ctx.LogSeq,
		View:       ctx.View,
		ShardID:    ctx.ShardID,
		TargetShards: append([]int(nil), ctx.TargetShards...),
		SeqVector:  append([]uint64(nil), ctx.SeqVector...),
		ClientID:   ctx.ClientID,
		ReqID:      ctx.ReqID,
		TxHash:     txHash,
		Method:     method,
		Path:       path,
		SessionID:  sessionID,
		StatusCode: resp.StatusCode,
		Timestamp:  deterministicTime(ctx),
	}
	if entry.Seq == 0 {
		entry.Seq = ctx.Seq
	}
	if err := sm.store.SaveSessionAndTxLog(nil, entry); err != nil {
		return errorResponse(http.StatusInternalServerError, fmt.Sprintf("Failed to persist tx log: %v", err))
	}

	return resp
}

func (sm *StateMachine) handleInfo() AppResponse {
	return jsonResponse(http.StatusOK, map[string]interface{}{
		"baseline": "sharper",
		"type":     "Committee-Sharded SharPer",
		"status":   "active",
	})
}

func (sm *StateMachine) handleGetSession(sessionID string) AppResponse {
	sess, err := sm.store.GetSession(sessionID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return errorResponse(http.StatusNotFound, fmt.Sprintf("Session %s does not exist", sessionID))
		}
		return errorResponse(http.StatusInternalServerError, err.Error())
	}
	return jsonResponse(http.StatusOK, sess)
}

func (sm *StateMachine) handleCreateSession(ctx ExecutionContext, rawBody string) (AppResponse, string) {
	var body struct {
		OperatorID string `json:"operator_id"`
	}
	if err := json.Unmarshal([]byte(rawBody), &body); err != nil {
		return errorResponse(http.StatusBadRequest, fmt.Sprintf("Invalid request body: %s", err.Error())), ""
	}
	if body.OperatorID == "" {
		return errorResponse(http.StatusBadRequest, "operator_id is required"), ""
	}

	now := deterministicTime(ctx)
	sessionID := "SES-" + deterministicID(ctx.ClientID, ctx.ReqID, "session", 8)

	sess := &Session{
		ID:          sessionID,
		OperatorID:  body.OperatorID,
		Status:      "active",
		IsCommitted: false,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	if err := sm.store.SaveSessionAndTxLog(sess, nil); err != nil {
		return errorResponse(http.StatusInternalServerError, fmt.Sprintf("Failed to create session: %v", err)), ""
	}

	return jsonResponse(http.StatusCreated, map[string]interface{}{
		"message":     "Session created successfully",
		"session_id":  sess.ID,
		"operator_id": sess.OperatorID,
		"status":      sess.Status,
		"baseline":    "sharper",
	}), sess.ID
}

func (sm *StateMachine) handleScanPackage(ctx ExecutionContext, sessionID, rawBody string) AppResponse {
	var body struct {
		PackageID string `json:"package_id"`
	}
	if err := json.Unmarshal([]byte(rawBody), &body); err != nil {
		return errorResponse(http.StatusBadRequest, fmt.Sprintf("Invalid request body: %s", err.Error()))
	}
	if body.PackageID == "" {
		return errorResponse(http.StatusBadRequest, "package_id is required")
	}

	sess, err := sm.store.GetSession(sessionID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return errorResponse(http.StatusNotFound, fmt.Sprintf("Session %s does not exist", sessionID))
		}
		return errorResponse(http.StatusInternalServerError, err.Error())
	}

	pkg, err := sm.store.GetPackage(body.PackageID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return errorResponse(http.StatusNotFound, fmt.Sprintf("Package %s does not exist", body.PackageID))
		}
		return errorResponse(http.StatusInternalServerError, err.Error())
	}

	pkgID := pkg.ID
	sess.PackageID = &pkgID
	sess.Package = &SessionPackageState{
		PackageID:  pkg.ID,
		Signature:  pkg.Signature,
		SupplierID: pkg.SupplierID,
		Supplier:   pkg.Supplier,
		Items:      pkg.Items,
		Status:     "pending_validation",
		IsTrusted:  false,
	}
	sess.UpdatedAt = deterministicTime(ctx)

	if err := sm.store.SaveSessionAndTxLog(sess, nil); err != nil {
		return errorResponse(http.StatusInternalServerError, fmt.Sprintf("Failed to update session: %v", err))
	}

	items := make([]map[string]interface{}, 0, len(pkg.Items))
	for _, item := range pkg.Items {
		items = append(items, map[string]interface{}{
			"item_id":     item.ID,
			"description": item.Description,
			"quantity":    item.Quantity,
		})
	}

	supplierName := "Unknown"
	if pkg.Supplier != nil {
		supplierName = pkg.Supplier.Name
	}

	return jsonResponse(http.StatusOK, map[string]interface{}{
		"message":            "Package scanned successfully",
		"package_id":         pkg.ID,
		"supplier":           supplierName,
		"expected_contents":  items,
		"supplier_signature": pkg.Signature,
		"status":             sess.Package.Status,
		"next_step":          "validate",
	})
}

func (sm *StateMachine) handleValidatePackage(ctx ExecutionContext, sessionID, rawBody string) AppResponse {
	var body struct {
		Signature string `json:"signature"`
		PackageID string `json:"package_id"`
	}
	if err := json.Unmarshal([]byte(rawBody), &body); err != nil {
		return errorResponse(http.StatusBadRequest, fmt.Sprintf("Invalid request body: %s", err.Error()))
	}
	if body.Signature == "" || body.PackageID == "" {
		return errorResponse(http.StatusBadRequest, "signature and package_id are required")
	}

	sess, err := sm.store.GetSession(sessionID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return errorResponse(http.StatusNotFound, fmt.Sprintf("Session %s does not exist", sessionID))
		}
		return errorResponse(http.StatusInternalServerError, err.Error())
	}

	pkg, err := sm.store.GetPackage(body.PackageID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return errorResponse(http.StatusNotFound, fmt.Sprintf("Package %s does not exist", body.PackageID))
		}
		return errorResponse(http.StatusInternalServerError, err.Error())
	}

	isValid := body.Signature == pkg.Signature
	if sess.Package == nil {
		pkgID := pkg.ID
		sess.PackageID = &pkgID
		sess.Package = &SessionPackageState{
			PackageID:  pkg.ID,
			Signature:  pkg.Signature,
			SupplierID: pkg.SupplierID,
			Supplier:   pkg.Supplier,
			Items:      pkg.Items,
		}
	}

	if isValid {
		sess.Package.IsTrusted = true
		sess.Package.Status = "validated"
	} else {
		sess.Package.IsTrusted = false
		sess.Package.Status = "validation_failed"
	}
	sess.UpdatedAt = deterministicTime(ctx)

	if err := sm.store.SaveSessionAndTxLog(sess, nil); err != nil {
		return errorResponse(http.StatusInternalServerError, fmt.Sprintf("Failed to update session: %v", err))
	}

	supplierName := "Unknown"
	if sess.Package.Supplier != nil {
		supplierName = sess.Package.Supplier.Name
	}

	if !isValid {
		return jsonResponse(http.StatusUnauthorized, map[string]interface{}{
			"error":      "Invalid signature",
			"message":    "Signature validation failed",
			"package_id": pkg.ID,
			"supplier":   supplierName,
			"is_trusted": false,
			"status":     sess.Package.Status,
		})
	}

	return jsonResponse(http.StatusOK, map[string]interface{}{
		"message":    "Package validated successfully",
		"package_id": pkg.ID,
		"supplier":   supplierName,
		"is_trusted": sess.Package.IsTrusted,
		"status":     sess.Package.Status,
		"next_step":  "qc",
	})
}

func (sm *StateMachine) handleQualityCheck(ctx ExecutionContext, sessionID, rawBody string) AppResponse {
	var body struct {
		Passed bool     `json:"passed"`
		Issues []string `json:"issues"`
	}
	if err := json.Unmarshal([]byte(rawBody), &body); err != nil {
		return errorResponse(http.StatusBadRequest, fmt.Sprintf("Invalid request body: %s", err.Error()))
	}

	sess, err := sm.store.GetSession(sessionID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return errorResponse(http.StatusNotFound, fmt.Sprintf("Session %s does not exist", sessionID))
		}
		return errorResponse(http.StatusInternalServerError, err.Error())
	}

	if sess.Package == nil || sess.PackageID == nil {
		return errorResponse(http.StatusNotFound, fmt.Sprintf("No package linked to session %s", sessionID))
	}

	issuesJSON, _ := json.Marshal(body.Issues)
	qcRecord := &QCRecord{
		ID:        "QC-" + deterministicID(ctx.ClientID, ctx.ReqID, "qc", 8),
		SessionID: sessionID,
		Passed:    body.Passed,
		Issues:    string(issuesJSON),
		CreatedAt: deterministicTime(ctx),
	}

	sess.QCRecord = qcRecord
	if body.Passed {
		sess.Package.Status = "qc_passed"
	} else {
		sess.Package.Status = "qc_failed"
	}
	sess.UpdatedAt = deterministicTime(ctx)

	if err := sm.store.SaveSessionAndTxLog(sess, nil); err != nil {
		return errorResponse(http.StatusInternalServerError, fmt.Sprintf("Failed to update session: %v", err))
	}

	return jsonResponse(http.StatusOK, map[string]interface{}{
		"message":    "Quality check completed",
		"qc_id":      qcRecord.ID,
		"passed":     qcRecord.Passed,
		"package_id": *sess.PackageID,
		"status":     sess.Package.Status,
		"next_step":  "label",
	})
}

func (sm *StateMachine) handleLabelPackage(ctx ExecutionContext, sessionID, rawBody string) AppResponse {
	var body struct {
		CourierID string `json:"courier_id"`
	}
	if err := json.Unmarshal([]byte(rawBody), &body); err != nil {
		return errorResponse(http.StatusBadRequest, fmt.Sprintf("Invalid request body: %s", err.Error()))
	}
	if body.CourierID == "" {
		return errorResponse(http.StatusBadRequest, "courier_id is required")
	}

	sess, err := sm.store.GetSession(sessionID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return errorResponse(http.StatusNotFound, fmt.Sprintf("Session %s does not exist", sessionID))
		}
		return errorResponse(http.StatusInternalServerError, err.Error())
	}

	courier, err := sm.store.GetCourier(body.CourierID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return errorResponse(http.StatusNotFound, fmt.Sprintf("Courier %s does not exist", body.CourierID))
		}
		return errorResponse(http.StatusInternalServerError, err.Error())
	}

	now := deterministicTime(ctx)
	label := &Label{
		ID:         "LBL-" + deterministicID(ctx.ClientID, ctx.ReqID, "label", 8),
		SessionID:  sessionID,
		CourierID:  body.CourierID,
		TrackingNo: "TRK-" + deterministicID(ctx.ClientID, ctx.ReqID, "track", 12),
		CreatedAt:  now,
		Courier:    courier,
	}

	sess.Label = label
	if sess.Package != nil {
		sess.Package.Status = "labeled"
	}
	sess.Status = "completed"
	sess.UpdatedAt = now

	if err := sm.store.SaveSessionAndTxLog(sess, nil); err != nil {
		return errorResponse(http.StatusInternalServerError, fmt.Sprintf("Failed to update session: %v", err))
	}

	return jsonResponse(http.StatusOK, map[string]interface{}{
		"message":     "Shipping label created",
		"label_id":    label.ID,
		"tracking_no": label.TrackingNo,
		"courier":     courier.Name,
		"session_id":  sessionID,
		"status":      sess.Status,
		"next_step":   "commit",
	})
}

func (sm *StateMachine) handleCommitSession(ctx ExecutionContext, sessionID string) AppResponse {
	sess, err := sm.store.GetSession(sessionID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return errorResponse(http.StatusNotFound, fmt.Sprintf("Session %s does not exist", sessionID))
		}
		return errorResponse(http.StatusInternalServerError, err.Error())
	}

	if sess.IsCommitted {
		txHash := ""
		if sess.TxHash != nil {
			txHash = *sess.TxHash
		}
		return jsonResponse(http.StatusConflict, map[string]interface{}{
			"error":   "Session already committed",
			"tx_hash": txHash,
		})
	}

	if sess.Status != "completed" {
		return jsonResponse(http.StatusBadRequest, map[string]interface{}{
			"error":          "Session must be completed before committing",
			"current_status": sess.Status,
		})
	}

	now := deterministicTime(ctx)
	txHash := deterministicHash(fmt.Sprintf("%s|%s|%d", sessionID, ctx.ReqID, ctx.Seq))
	blockHeight := int64(ctx.Seq)

	sess.IsCommitted = true
	sess.Status = "committed"
	sess.TxHash = &txHash
	sess.BlockHeight = &blockHeight
	sess.CommitTime = &now
	sess.UpdatedAt = now

	if err := sm.store.SaveSessionAndTxLog(sess, nil); err != nil {
		return errorResponse(http.StatusInternalServerError, fmt.Sprintf("Failed to commit session: %v", err))
	}

	return jsonResponse(http.StatusOK, map[string]interface{}{
		"message":      "Session committed successfully",
		"session_id":   sessionID,
		"tx_hash":      txHash,
		"block_height": blockHeight,
		"status":       sess.Status,
		"baseline":     "sharper",
	})
}

func matchSessionAction(path, action string) bool {
	parts := strings.Split(path, "/")
	return len(parts) == 4 && parts[0] == "" && parts[1] == "session" && parts[2] != "" && parts[3] == action
}

func matchSessionGet(path string) bool {
	parts := strings.Split(path, "/")
	return len(parts) == 3 && parts[0] == "" && parts[1] == "session" && parts[2] != ""
}

func extractSessionID(path string) string {
	parts := strings.Split(path, "/")
	if len(parts) >= 3 {
		return parts[2]
	}
	return ""
}

func deterministicTime(ctx ExecutionContext) time.Time {
	if ctx.TimestampUnixNano > 0 {
		return time.Unix(0, ctx.TimestampUnixNano).UTC()
	}
	return time.Unix(int64(ctx.Seq), 0).UTC()
}

func deterministicHash(input string) string {
	sum := sha256.Sum256([]byte(input))
	return hex.EncodeToString(sum[:])
}

func deterministicID(clientID, reqID, salt string, hexLen int) string {
	h := deterministicHash(fmt.Sprintf("%s|%s|%s", clientID, reqID, salt))
	if hexLen > len(h) {
		hexLen = len(h)
	}
	return h[:hexLen]
}

func jsonResponse(statusCode int, payload interface{}) AppResponse {
	raw, _ := json.Marshal(payload)
	return AppResponse{
		StatusCode: statusCode,
		Body:       string(raw),
	}
}

func errorResponse(statusCode int, msg string) AppResponse {
	return jsonResponse(statusCode, map[string]string{
		"error": msg,
	})
}
