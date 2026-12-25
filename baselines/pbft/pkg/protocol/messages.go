package protocol

import (
	"fmt"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/app"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/pbft/pkg/crypto"
)

const (
	MsgTypeClientHello   = "CLIENT_HELLO"
	MsgTypeClientReady   = "CLIENT_READY"
	MsgTypeReplyRecovery = "REPLY_RECOVERY"
	MsgTypeRequest       = "REQUEST"
	MsgTypePrePrepare    = "PRE_PREPARE"
	MsgTypePrepare       = "PREPARE"
	MsgTypeCommit        = "COMMIT"
	MsgTypeReply         = "REPLY"
	MsgTypeCheckpoint    = "CHECKPOINT"
	MsgTypeViewChange    = "VIEW_CHANGE"
	MsgTypeNewView       = "NEW_VIEW"
)

// ClientHello registers a client mux connection with a replica so replies can be pushed back.
type ClientHello struct {
	MuxID string `json:"mux_id"`
}

// ClientReady confirms that a replica has registered the client's reply route.
type ClientReady struct {
	MuxID string `json:"mux_id"`
}

// ReplyRecovery asks a replica to resend its cached reply for a request.
// Replicas without a committed reply ignore the message.
type ReplyRecovery struct {
	ClientID string `json:"client_id"`
	MuxID    string `json:"mux_id"`
	ReqID    string `json:"req_id"`
}

// ClientRequest is the initial client operation submitted to PBFT consensus.
type ClientRequest struct {
	ClientID          string         `json:"client_id"`
	MuxID             string         `json:"mux_id"`
	ReqID             string         `json:"req_id"`
	TimestampUnixNano int64          `json:"timestamp_unix_nano"`
	Operation         app.AppRequest `json:"operation"`
	Signature         []byte         `json:"signature,omitempty"`
}

// Digest returns the deterministic SHA-256 hex digest of the request payload.
func (r ClientRequest) Digest() string {
	canon := fmt.Sprintf("%s|%s|%d|%s|%s|%s",
		r.ClientID, r.ReqID, r.TimestampUnixNano, r.Operation.Method, r.Operation.Path, r.Operation.Body)
	return crypto.HashBytes([]byte(canon))
}

// PrePrepare is broadcast by the primary for view v and sequence s.
type PrePrepare struct {
	View      uint64        `json:"view"`
	Seq       uint64        `json:"seq"`
	Digest    string        `json:"digest"`
	ReplicaID int           `json:"replica_id"`
	Request   ClientRequest `json:"request"`
	Signature []byte        `json:"signature"`
}

// SigningBytes returns the canonical byte slice signed by the primary.
func (p PrePrepare) SigningBytes() []byte {
	return []byte(fmt.Sprintf("PRE-PREPARE|%d|%d|%s|%d", p.View, p.Seq, p.Digest, p.ReplicaID))
}

// Prepare is broadcast by backups after validating a PrePrepare.
type Prepare struct {
	View      uint64 `json:"view"`
	Seq       uint64 `json:"seq"`
	Digest    string `json:"digest"`
	ReplicaID int    `json:"replica_id"`
	Signature []byte `json:"signature"`
}

// SigningBytes returns the canonical byte slice signed by the backup.
func (p Prepare) SigningBytes() []byte {
	return []byte(fmt.Sprintf("PREPARE|%d|%d|%s|%d", p.View, p.Seq, p.Digest, p.ReplicaID))
}

// Commit is broadcast by every replica once prepared(m, v, s) holds.
type Commit struct {
	View      uint64 `json:"view"`
	Seq       uint64 `json:"seq"`
	Digest    string `json:"digest"`
	ReplicaID int    `json:"replica_id"`
	Signature []byte `json:"signature"`
}

// SigningBytes returns the canonical byte slice signed by the replica.
func (c Commit) SigningBytes() []byte {
	return []byte(fmt.Sprintf("COMMIT|%d|%d|%s|%d", c.View, c.Seq, c.Digest, c.ReplicaID))
}

// Reply is sent by every replica directly to the client after ordered execution.
type Reply struct {
	View         uint64          `json:"view"`
	Seq          uint64          `json:"seq"`
	ClientID     string          `json:"client_id"`
	MuxID        string          `json:"mux_id"`
	ReqID        string          `json:"req_id"`
	ReplicaID    int             `json:"replica_id"`
	Response     app.AppResponse `json:"response"`
	ResultDigest string          `json:"result_digest"`
	Signature    []byte          `json:"signature"`
}

// ComputeResultDigest calculates the deterministic digest of the executed response.
func ComputeResultDigest(resp app.AppResponse) string {
	return crypto.HashBytes([]byte(fmt.Sprintf("%d|%s", resp.StatusCode, resp.Body)))
}

// SigningBytes returns the canonical byte slice signed by the replying replica.
func (r Reply) SigningBytes() []byte {
	return []byte(fmt.Sprintf("REPLY|%d|%d|%s|%s|%d|%s",
		r.View, r.Seq, r.ClientID, r.ReqID, r.ReplicaID, r.ResultDigest))
}

// Checkpoint is broadcast periodically to advance the stable low watermark.
type Checkpoint struct {
	Seq         uint64 `json:"seq"`
	StateDigest string `json:"state_digest"`
	ReplicaID   int    `json:"replica_id"`
	Signature   []byte `json:"signature"`
}

// SigningBytes returns the canonical byte slice signed by the checkpointing replica.
func (cp Checkpoint) SigningBytes() []byte {
	return []byte(fmt.Sprintf("CHECKPOINT|%d|%s|%d", cp.Seq, cp.StateDigest, cp.ReplicaID))
}

// PreparedProof captures a prepared request certificate carried inside a ViewChange.
type PreparedProof struct {
	PrePrepare PrePrepare `json:"pre_prepare"`
	Prepares   []Prepare  `json:"prepares"`
}

// ViewChange is broadcast when a replica suspects the primary is faulty or stalled.
type ViewChange struct {
	NewView       uint64          `json:"new_view"`
	LastStableSeq uint64          `json:"last_stable_seq"`
	Checkpoints   []Checkpoint    `json:"checkpoints,omitempty"`
	PreparedSet   []PreparedProof `json:"prepared_set,omitempty"`
	ReplicaID     int             `json:"replica_id"`
	Signature     []byte          `json:"signature"`
}

// SigningBytes returns the canonical byte slice signed for a view change.
func (vc ViewChange) SigningBytes() []byte {
	return []byte(fmt.Sprintf("VIEW-CHANGE|%d|%d|%d|%d",
		vc.NewView, vc.LastStableSeq, len(vc.PreparedSet), vc.ReplicaID))
}

// NewView is broadcast by the new primary after collecting a safe quorum of valid ViewChanges.
type NewView struct {
	NewView     uint64       `json:"new_view"`
	MinS        uint64       `json:"min_s"`
	MaxS        uint64       `json:"max_s"`
	ViewChanges []ViewChange `json:"view_changes"`
	PrePrepares []PrePrepare `json:"pre_prepares"`
	ReplicaID   int          `json:"replica_id"`
	Signature   []byte       `json:"signature"`
}

// SigningBytes returns the canonical byte slice signed by the new primary.
func (nv NewView) SigningBytes() []byte {
	return []byte(fmt.Sprintf("NEW-VIEW|%d|%d|%d|%d", nv.NewView, nv.MinS, nv.MaxS, nv.ReplicaID))
}
