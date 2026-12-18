package protocol

import (
	"fmt"
	"strings"

	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/app"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/crypto"
	"github.com/ahmadzakiakmal/thesis-extension/baselines/sharper/pkg/transport"
)

const (
	MsgTypeClientHello    = "CLIENT_HELLO"
	MsgTypeRequest        = "REQUEST"
	MsgTypePrePrepare     = "PRE_PREPARE"
	MsgTypePrepare        = "PREPARE"
	MsgTypeCommit         = "COMMIT"
	MsgTypeReply          = "REPLY"
	MsgTypeCrossPropose   = "CROSS_PROPOSE"
	MsgTypeCrossAccept    = "CROSS_ACCEPT"
	MsgTypeCrossSuperPropose = "CROSS_SUPER_PROPOSE"
	MsgTypeCrossSuperAccept  = "CROSS_SUPER_ACCEPT"
	MsgTypeCrossCommit    = "CROSS_COMMIT"
	MsgTypeCrossReply     = "CROSS_REPLY"
	MsgTypeAcceptQuery    = "ACCEPT_QUERY"
	MsgTypeCommitQuery    = "COMMIT_QUERY"
	MsgTypeFailureQuery   = "FAILURE_QUERY"
	MsgTypeNewPrimary     = "NEW_PRIMARY"
	MsgTypeViewChange     = "VIEW_CHANGE"
	MsgTypeNewView        = "NEW_VIEW"
)

const (
	ScopeIntraShard = "intra_shard"
	ScopeCrossShard = "cross_shard"
)

type ClientHello struct { MuxID string `json:"mux_id"` }

// ClientRequest is signed by the deterministic benchmark client key.
type ClientRequest struct {
	ClientID          string         `json:"client_id"`
	MuxID             string         `json:"mux_id"`
	ReqID             string         `json:"req_id"`
	TimestampUnixNano int64          `json:"timestamp_unix_nano"`
	InitiatorShard    int            `json:"initiator_shard"`
	TargetShards      []int          `json:"target_shards"`
	Operation         app.AppRequest `json:"operation"`
	Signature         []byte         `json:"signature,omitempty"`
}

func (r ClientRequest) SigningBytes() []byte {
	return []byte(fmt.Sprintf("REQUEST|%s|%s|%s|%d|%d|%s|%s|%s|%s", r.ClientID, r.MuxID, r.ReqID,
		r.TimestampUnixNano, r.InitiatorShard, strings.Join(intsToStrings(r.TargetShards), ","),
		r.Operation.Method, r.Operation.Path, r.Operation.Body))
}
func (r ClientRequest) Digest() string { return crypto.HashBytes(r.SigningBytes()) }

type PrePrepare struct {
	View      uint64        `json:"view"`
	Seq       uint64        `json:"seq"`
	Digest    string        `json:"digest"`
	ShardID   int           `json:"shard_id"`
	ReplicaID int           `json:"replica_id"`
	Request   ClientRequest `json:"request"`
	Signature []byte        `json:"signature"`
}
func (p PrePrepare) SigningBytes() []byte {
	return []byte(fmt.Sprintf("PRE-PREPARE|%d|%d|%d|%s|%d", p.View, p.Seq, p.ShardID, p.Digest, p.ReplicaID))
}

type Prepare struct {
	View      uint64 `json:"view"`
	Seq       uint64 `json:"seq"`
	Digest    string `json:"digest"`
	ShardID   int    `json:"shard_id"`
	ReplicaID int    `json:"replica_id"`
	Signature []byte `json:"signature"`
}
func (p Prepare) SigningBytes() []byte {
	return []byte(fmt.Sprintf("PREPARE|%d|%d|%d|%s|%d", p.View, p.Seq, p.ShardID, p.Digest, p.ReplicaID))
}

type Commit struct {
	View      uint64 `json:"view"`
	Seq       uint64 `json:"seq"`
	Digest    string `json:"digest"`
	ShardID   int    `json:"shard_id"`
	ReplicaID int    `json:"replica_id"`
	Signature []byte `json:"signature"`
}
func (c Commit) SigningBytes() []byte {
	return []byte(fmt.Sprintf("COMMIT|%d|%d|%d|%s|%d", c.View, c.Seq, c.ShardID, c.Digest, c.ReplicaID))
}

type Reply struct {
	View         uint64          `json:"view"`
	Seq          uint64          `json:"seq"`
	ShardID      int             `json:"shard_id"`
	TargetShards []int           `json:"target_shards"`
	ClientID     string          `json:"client_id"`
	MuxID        string          `json:"mux_id"`
	ReqID        string          `json:"req_id"`
	ReplicaID    int             `json:"replica_id"`
	Response     app.AppResponse `json:"response"`
	ResultDigest string          `json:"result_digest"`
	Signature    []byte          `json:"signature"`
}
func ComputeResultDigest(resp app.AppResponse) string {
	return crypto.HashBytes([]byte(fmt.Sprintf("%d|%s", resp.StatusCode, resp.Body)))
}
func (r Reply) SigningBytes() []byte {
	return []byte(fmt.Sprintf("REPLY|%d|%d|%d|%s|%s|%s|%d|%s|%s", r.View, r.Seq, r.ShardID,
		r.ClientID, r.MuxID, r.ReqID, r.ReplicaID, strings.Join(intsToStrings(r.TargetShards), ","), r.ResultDigest))
}

// CrossPropose starts Algorithm 3 with the initiator primary's local sequence number.
type CrossPropose struct {
	View          uint64        `json:"view"`
	InitiatorShard int          `json:"initiator_shard"`
	InitiatorSeq  uint64        `json:"initiator_seq"`
	TargetShards  []int         `json:"target_shards"`
	Digest        string        `json:"digest"`
	Request       ClientRequest `json:"request"`
	ReplicaID     int           `json:"replica_id"`
	Signature     []byte        `json:"signature"`
}
func (p CrossPropose) SigningBytes() []byte {
	return []byte(fmt.Sprintf("CROSS-PROPOSE|%d|%d|%d|%s|%s|%d", p.View, p.InitiatorShard,
		p.InitiatorSeq, strings.Join(intsToStrings(p.TargetShards), ","), p.Digest, p.ReplicaID))
}

// CrossAccept is a replica's vote for a request and its shard-local sequence slot.
type CrossAccept struct {
	View           uint64 `json:"view"`
	InitiatorShard int    `json:"initiator_shard"`
	InitiatorSeq   uint64 `json:"initiator_seq"`
	ShardID        int    `json:"shard_id"`
	LocalSeq       uint64 `json:"local_seq"`
	TargetShards   []int  `json:"target_shards"`
	Digest         string `json:"digest"`
	ReplicaID      int    `json:"replica_id"`
	Signature      []byte `json:"signature"`
}
func (a CrossAccept) SigningBytes() []byte {
	return []byte(fmt.Sprintf("CROSS-ACCEPT|%d|%d|%d|%d|%d|%s|%d", a.View,
		a.InitiatorShard, a.InitiatorSeq, a.ShardID, a.LocalSeq, a.Digest, a.ReplicaID))
}

// CrossSuperPropose asks involved shard primaries to reserve slots before accept voting.
type CrossSuperPropose struct { CrossPropose }

// CrossSuperAccept fixes the local sequence assigned by a shard primary.
type CrossSuperAccept struct {
	View           uint64 `json:"view"`
	InitiatorShard int    `json:"initiator_shard"`
	InitiatorSeq   uint64 `json:"initiator_seq"`
	ShardID        int    `json:"shard_id"`
	LocalSeq       uint64 `json:"local_seq"`
	TargetShards   []int  `json:"target_shards"`
	Digest         string `json:"digest"`
	RetireDigest   string `json:"retire_digest,omitempty"`
	RetireSeq      uint64 `json:"retire_seq,omitempty"`
	ReplicaID      int    `json:"replica_id"`
	Signature      []byte `json:"signature"`
}
func (a CrossSuperAccept) SigningBytes() []byte {
	return []byte(fmt.Sprintf("CROSS-SUPER-ACCEPT|%d|%d|%d|%d|%d|%s|%s|%d|%d", a.View,
		a.InitiatorShard, a.InitiatorSeq, a.ShardID, a.LocalSeq, a.Digest,
		a.RetireDigest, a.RetireSeq, a.ReplicaID))
}

// CrossCommit carries the canonical vector of per-cluster sequence numbers.
type CrossCommit struct {
	View           uint64   `json:"view"`
	InitiatorShard int      `json:"initiator_shard"`
	InitiatorSeq   uint64   `json:"initiator_seq"`
	TargetShards   []int    `json:"target_shards"`
	SeqVector      []uint64 `json:"seq_vector"`
	Digest         string   `json:"digest"`
	ReplicaID      int      `json:"replica_id"`
	Signature      []byte   `json:"signature"`
}
func (c CrossCommit) SigningBytes() []byte {
	return []byte(fmt.Sprintf("CROSS-COMMIT|%d|%d|%d|%s|%s|%s|%d", c.View,
		c.InitiatorShard, c.InitiatorSeq, strings.Join(intsToStrings(c.TargetShards), ","),
		strings.Join(uintsToStrings(c.SeqVector), ","), c.Digest, c.ReplicaID))
}

type CrossReply struct { Reply }

type AcceptQuery struct {
	InitiatorShard int    `json:"initiator_shard"`
	InitiatorSeq   uint64 `json:"initiator_seq"`
	Digest         string `json:"digest"`
	ReplicaID      int    `json:"replica_id"`
	Signature      []byte `json:"signature"`
}
func (q AcceptQuery) SigningBytes() []byte { return []byte(fmt.Sprintf("ACCEPT-QUERY|%d|%d|%s|%d", q.InitiatorShard, q.InitiatorSeq, q.Digest, q.ReplicaID)) }

type CommitQuery struct {
	InitiatorShard int    `json:"initiator_shard"`
	InitiatorSeq   uint64 `json:"initiator_seq"`
	Digest         string `json:"digest"`
	ReplicaID      int    `json:"replica_id"`
	Signature      []byte `json:"signature"`
}
func (q CommitQuery) SigningBytes() []byte { return []byte(fmt.Sprintf("COMMIT-QUERY|%d|%d|%s|%d", q.InitiatorShard, q.InitiatorSeq, q.Digest, q.ReplicaID)) }

type FailureQuery struct {
	ShardID   int    `json:"shard_id"`
	NewView   uint64 `json:"new_view"`
	ReplicaID int    `json:"replica_id"`
	Signature []byte `json:"signature"`
}
func (q FailureQuery) SigningBytes() []byte { return []byte(fmt.Sprintf("FAILURE-QUERY|%d|%d|%d", q.ShardID, q.NewView, q.ReplicaID)) }

type NewPrimary struct {
	ShardID      int          `json:"shard_id"`
	View         uint64       `json:"view"`
	ReplicaID    int          `json:"replica_id"`
	NextSeq      uint64       `json:"next_seq"`
	Certificates []ViewChange `json:"certificates,omitempty"`
	Signature    []byte       `json:"signature"`
}
func (n NewPrimary) SigningBytes() []byte {
	ids := make([]int, 0, len(n.Certificates))
	for _, cert := range n.Certificates { ids = append(ids, cert.ReplicaID) }
	return []byte(fmt.Sprintf("NEW-PRIMARY|%d|%d|%d|%d|%s", n.ShardID, n.View, n.ReplicaID, n.NextSeq, strings.Join(intsToStrings(ids), ",")))
}

type ViewChange struct {
	ShardID   int    `json:"shard_id"`
	NewView   uint64 `json:"new_view"`
	ReplicaID int    `json:"replica_id"`
	Signature []byte `json:"signature"`
}
func (v ViewChange) SigningBytes() []byte { return []byte(fmt.Sprintf("VIEW-CHANGE|%d|%d|%d", v.ShardID, v.NewView, v.ReplicaID)) }

type NodeStatus struct {
	ReplicaID      int                   `json:"replica_id"`
	ShardID        int                   `json:"shard_id"`
	LocalID        int                   `json:"local_id"`
	Name           string                `json:"name"`
	NumShards      int                   `json:"num_shards"`
	NodesPerShard  int                   `json:"nodes_per_shard"`
	FPerShard      int                   `json:"f_per_shard"`
	View           uint64                `json:"view"`
	IsPrimary      bool                  `json:"is_primary"`
	NextSeq        uint64                `json:"next_seq"`
	LastExecSeq    uint64                `json:"last_exec_seq"`
	InViewChange   bool                  `json:"in_view_change"`
	Network        NetworkStats          `json:"network"`
	Storage        StorageStats          `json:"storage"`
}

// Aliases let status expose package metrics without coupling this file to transport/app.
type NetworkStats = transport.NetworkStats
type StorageStats = app.StorageStats

func intsToStrings(values []int) []string {
	out := make([]string, len(values))
	for i, v := range values { out[i] = fmt.Sprint(v) }
	return out
}
func uintsToStrings(values []uint64) []string {
	out := make([]string, len(values))
	for i, v := range values { out[i] = fmt.Sprint(v) }
	return out
}

