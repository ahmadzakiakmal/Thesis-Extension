package app

import "time"

// Supplier mirrors layer-2/repository/models.Supplier.
type Supplier struct {
	ID      string `json:"supplier_id"`
	Name    string `json:"name"`
	Country string `json:"country"`
}

// Courier mirrors layer-2/repository/models.Courier.
type Courier struct {
	ID   string `json:"courier_id"`
	Name string `json:"name"`
}

// Item mirrors layer-2/repository/models.Item.
type Item struct {
	ID          string `json:"item_id"`
	PackageID   string `json:"package_id"`
	Description string `json:"description"`
	Quantity    int    `json:"quantity"`
}

// Package mirrors layer-2/repository/models.Package.
type Package struct {
	ID         string    `json:"package_id"`
	Signature  string    `json:"signature"`
	SupplierID string    `json:"supplier_id"`
	Status     string    `json:"status"`
	IsTrusted  bool      `json:"is_trusted"`
	SessionID  *string   `json:"session_id,omitempty"`
	Supplier   *Supplier `json:"supplier,omitempty"`
	Items      []Item    `json:"items,omitempty"`
}

// QCRecord mirrors layer-2/repository/models.QCRecord.
type QCRecord struct {
	ID        string    `json:"qc_id"`
	SessionID string    `json:"session_id"`
	Passed    bool      `json:"passed"`
	Issues    string    `json:"issues"` // JSON-encoded array of issues
	CreatedAt time.Time `json:"created_at"`
}

// Label mirrors layer-2/repository/models.Label.
type Label struct {
	ID         string    `json:"label_id"`
	SessionID  string    `json:"session_id"`
	CourierID  string    `json:"courier_id"`
	TrackingNo string    `json:"tracking_no"`
	CreatedAt  time.Time `json:"created_at"`
	Courier    *Courier  `json:"courier,omitempty"`
}

// SessionPackageState stores the per-session package lifecycle snapshot so
// concurrent clients scanning the same catalog package ID do not race on a
// shared Package.SessionID field.
type SessionPackageState struct {
	PackageID  string    `json:"package_id"`
	Signature  string    `json:"signature"`
	SupplierID string    `json:"supplier_id"`
	Supplier   *Supplier `json:"supplier,omitempty"`
	Items      []Item    `json:"items,omitempty"`
	Status     string    `json:"status"`
	IsTrusted  bool      `json:"is_trusted"`
}

// Session mirrors layer-2/repository/models.Session with deterministic commit metadata.
type Session struct {
	ID          string               `json:"session_id"`
	OperatorID  string               `json:"operator_id"`
	Status      string               `json:"status"` // active, completed, committed
	IsCommitted bool                 `json:"is_committed"`
	PackageID   *string              `json:"package_id,omitempty"`
	CreatedAt   time.Time            `json:"created_at"`
	UpdatedAt   time.Time            `json:"updated_at"`
	TxHash      *string              `json:"tx_hash,omitempty"`
	BlockHeight *int64               `json:"block_height,omitempty"`
	CommitTime  *time.Time           `json:"commit_time,omitempty"`
	Package     *SessionPackageState `json:"package,omitempty"`
	QCRecord    *QCRecord            `json:"qc_record,omitempty"`
	Label       *Label               `json:"label,omitempty"`
}

// TxLogEntry records the shard-local DAG view of a committed SharPer transaction.
type TxLogEntry struct {
	Seq        uint64    `json:"seq"`
	View       uint64    `json:"view"`
	ShardID    int       `json:"shard_id"`
	TargetShards []int   `json:"target_shards,omitempty"`
	SeqVector  []uint64  `json:"seq_vector,omitempty"`
	ClientID   string    `json:"client_id"`
	ReqID      string    `json:"req_id"`
	TxHash     string    `json:"tx_hash"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	SessionID  string    `json:"session_id,omitempty"`
	StatusCode int       `json:"status_code"`
	Timestamp  time.Time `json:"timestamp"`
}

// StorageStats reports both raw serialized logical state size and physical bbolt disk size
// for apples-to-apples storage overhead benchmarking across baselines.
type StorageStats struct {
	LogicalStateBytes int64 `json:"logical_state_bytes"`
	DiskBytes         int64 `json:"disk_bytes"`
	SessionBytes      int64 `json:"session_bytes"`
	PackageBytes      int64 `json:"package_bytes"`
	TxLogBytes        int64 `json:"tx_log_bytes"`
	SessionCount      int   `json:"session_count"`
	PackageCount      int   `json:"package_count"`
	TxLogCount        int   `json:"tx_log_count"`
}
