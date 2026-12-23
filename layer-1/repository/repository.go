package repository

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ahmadzakiakmal/thesis-extension/layer-1/repository/models"
	cmtrpc "github.com/cometbft/cometbft/rpc/client/local"
	cmtrpctypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// PostgreSQL error codes
const (
	PgErrForeignKeyViolation = "23503"
	PgErrUniqueViolation     = "23505"
)

// ConsensusPayload represents data for L1 BFT consensus
type ConsensusPayload interface{}

// ConsensusResult contains the result of L1 consensus
type ConsensusResult struct {
	TxHash      string
	BlockHeight int64
	Code        uint32
	Error       error
}

// RepositoryError represents repository layer errors
type RepositoryError struct {
	Code    string
	Message string
	Detail  string
}

// ShardedCommitRequest represents commit from L2 shard
type ShardedCommitRequest struct {
	ShardID     string                 `json:"shard_id"`
	ClientGroup string                 `json:"client_group"`
	SessionID   string                 `json:"session_id"`
	OperatorID  string                 `json:"operator_id"`
	SessionData map[string]interface{} `json:"session_data"`
	L2NodeID    string                 `json:"l2_node_id"`
	Timestamp   time.Time              `json:"timestamp"`
}

type Repository struct {
	db        *gorm.DB
	rpcClient *cmtrpc.Local
}

func NewRepository() *Repository {
	return &Repository{}
}

// ConnectDB establishes database connection and performs migrations
func (r *Repository) ConnectDB(dsn string) {
	for i := range 10 {
		log.Printf("Connection attempt %d...\n", i+1)
		DB, err := gorm.Open(postgres.Open(dsn))
		if err != nil {
			log.Printf("Connection attempt %d, failed: %v\n", i+1, err)
			time.Sleep(2 * time.Second)
			continue
		}
		r.db = DB
		break
	}

	if r.db != nil {
		r.Migrate()
		r.Seed()
		log.Println("Connected to DB and completed setup")
	} else {
		log.Println("Failed to connect to DB")
	}
}

// Migrate performs database schema migrations
func (r *Repository) Migrate() {
	migrator := r.db.Migrator()

	// 1. ShardInfo has no dependencies - create it first
	if !migrator.HasTable(&models.ShardInfo{}) {
		if err := migrator.CreateTable(&models.ShardInfo{}); err != nil {
			log.Printf("Error creating ShardInfo table: %v", err)
			return
		}
		log.Println("✓ ShardInfo table created")
	} else {
		log.Println("✓ ShardInfo table already exists")
	}

	// 2. Operator depends on ShardInfo
	if !migrator.HasTable(&models.Operator{}) {
		if err := migrator.CreateTable(&models.Operator{}); err != nil {
			log.Printf("Error creating Operator table: %v", err)
			return
		}
		log.Println("✓ Operator table created")
	} else {
		log.Println("✓ Operator table already exists")
	}

	// 3. Session depends on ShardInfo
	if !migrator.HasTable(&models.Session{}) {
		if err := migrator.CreateTable(&models.Session{}); err != nil {
			log.Printf("Error creating Session table: %v", err)
			return
		}
		log.Println("✓ Session table created")
	} else {
		log.Println("✓ Session table already exists")
	}

	// 4. Transaction depends on ShardInfo and Session
	if !migrator.HasTable(&models.Transaction{}) {
		if err := migrator.CreateTable(&models.Transaction{}); err != nil {
			log.Printf("Error creating Transaction table: %v", err)
			return
		}
		log.Println("✓ Transaction table created")
	} else {
		log.Println("✓ Transaction table already exists")
	}

	log.Println("Database migration completed successfully")
}

// Seed initializes database with test data
func (r *Repository) Seed() {
	// Check if data already exists
	var existingShardCount int64
	r.db.Model(&models.ShardInfo{}).Count(&existingShardCount)
	if existingShardCount > 0 {
		log.Println("Seed data already exists, skipping...")
		return
	}

	log.Println("Seeding database with shard data...")

	shardCount := configuredL2ShardCount()
	shards := buildShardSeed(shardCount)
	for _, shard := range shards {
		if err := r.db.Create(&shard).Error; err != nil {
			log.Printf("Error creating shard %s: %v", shard.ShardID, err)
		}
	}

	operators := buildOperatorSeed(shardCount)
	for _, operator := range operators {
		if err := r.db.Create(&operator).Error; err != nil {
			log.Printf("Error creating operator %s: %v", operator.ID, err)
		}
	}

	log.Printf("Database seeding completed successfully with %d shards", shardCount)
}

func configuredL2ShardCount() int {
	const defaultShardCount = 2
	raw := strings.TrimSpace(os.Getenv("L1_SHARD_COUNT"))
	if raw == "" {
		return defaultShardCount
	}

	count, err := strconv.Atoi(raw)
	if err != nil || count < 1 || count > 52 {
		log.Printf("Invalid L1_SHARD_COUNT %q, using default %d", raw, defaultShardCount)
		return defaultShardCount
	}
	return count
}

func buildShardSeed(count int) []models.ShardInfo {
	shards := make([]models.ShardInfo, 0, count)
	for index := 0; index < count; index++ {
		suffix := shardSuffix(index)
		shardID := "shard-" + suffix
		shards = append(shards, models.ShardInfo{
			ShardID:     shardID,
			ClientGroup: "group-" + suffix,
			L2NodeID:    "l2-node-" + suffix,
			L2Endpoint:  "http://l2-shard-" + suffix + ":7000",
			Status:      "active",
		})
	}
	return shards
}

func buildOperatorSeed(shardCount int) []models.Operator {
	operatorTemplates := []models.Operator{
		{ID: "OPR-001", Name: "John Smith", Role: "Warehouse Manager", AccessLevel: "Admin", ShardID: "shard-a"},
		{ID: "OPR-002", Name: "Sarah Lee", Role: "Quality Control", AccessLevel: "Standard", ShardID: "shard-a"},
		{ID: "OPR-003", Name: "Raj Patel", Role: "Logistics Coordinator", AccessLevel: "Standard", ShardID: "shard-b"},
		{ID: "OPR-004", Name: "Maria Garcia", Role: "Inventory Clerk", AccessLevel: "Basic", ShardID: "shard-b"},
		{ID: "OPR-005", Name: "Chen Wei", Role: "Warehouse Supervisor", AccessLevel: "Admin", ShardID: "shard-c"},
		{ID: "OPR-006", Name: "Ahmed Hassan", Role: "Shipping Clerk", AccessLevel: "Standard", ShardID: "shard-c"},
		{ID: "OPR-007", Name: "Emma Wilson", Role: "Quality Inspector", AccessLevel: "Standard", ShardID: "shard-d"},
		{ID: "OPR-008", Name: "Luis Rodriguez", Role: "Inventory Manager", AccessLevel: "Admin", ShardID: "shard-d"},
	}

	operators := make([]models.Operator, 0, shardCount*2)
	for index := 0; index < shardCount*2; index++ {
		suffix := shardSuffix(index / 2)
		if index < len(operatorTemplates) {
			operator := operatorTemplates[index]
			operator.ShardID = "shard-" + suffix
			operators = append(operators, operator)
			continue
		}

		operators = append(operators, models.Operator{
			ID:          fmt.Sprintf("OPR-%03d", index+1),
			Name:        fmt.Sprintf("Warehouse Operator %03d", index+1),
			Role:        "Standard",
			AccessLevel: "Standard",
			ShardID:     "shard-" + suffix,
		})
	}
	return operators
}

func shardSuffix(index int) string {
	var suffix []byte
	for index >= 0 {
		suffix = append(suffix, byte('a'+index%26))
		index = index/26 - 1
	}
	for left, right := 0, len(suffix)-1; left < right; left, right = left+1, right-1 {
		suffix[left], suffix[right] = suffix[right], suffix[left]
	}
	return string(suffix)
}

// SetupRpcClient configures the RPC client for BFT consensus
func (r *Repository) SetupRpcClient(rpcClient *cmtrpc.Local) {
	r.rpcClient = rpcClient
}

// ReceiveShardCommit handles commits from L2 shards
func (r *Repository) ReceiveShardCommit(commitReq *ShardedCommitRequest) (*models.Transaction, *RepositoryError) {
	dbTx := r.db.Begin()
	if dbTx.Error != nil {
		return nil, &RepositoryError{
			Code:    "DATABASE_ERROR",
			Message: "Failed to start transaction",
			Detail:  dbTx.Error.Error(),
		}
	}

	// Verify shard exists
	var shard models.ShardInfo
	err := dbTx.Where("shard_id = ?", commitReq.ShardID).First(&shard).Error
	if err != nil {
		dbTx.Rollback()
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, &RepositoryError{
				Code:    "SHARD_NOT_FOUND",
				Message: "Unknown shard",
				Detail:  fmt.Sprintf("Shard %s not registered in L1", commitReq.ShardID),
			}
		}
		return nil, &RepositoryError{
			Code:    "DATABASE_ERROR",
			Message: "Database error",
			Detail:  err.Error(),
		}
	}

	// Convert session data to JSON
	sessionDataBytes, err := json.Marshal(commitReq.SessionData)
	if err != nil {
		dbTx.Rollback()
		return nil, &RepositoryError{
			Code:    "SERIALIZATION_ERROR",
			Message: "Failed to serialize session data",
			Detail:  err.Error(),
		}
	}

	// Create session record
	session := models.Session{
		ID:          commitReq.SessionID,
		ShardID:     commitReq.ShardID,
		ClientGroup: commitReq.ClientGroup,
		OperatorID:  commitReq.OperatorID,
		Status:      "committed",
		IsCommitted: true,
		SessionData: string(sessionDataBytes),
	}

	err = dbTx.Create(&session).Error
	if err != nil {
		dbTx.Rollback()
		pgErr, isPgError := err.(*pgconn.PgError)
		if isPgError && pgErr.Code == PgErrUniqueViolation {
			return nil, &RepositoryError{
				Code:    "SESSION_EXISTS",
				Message: "Session already exists",
				Detail:  fmt.Sprintf("Session %s already committed", commitReq.SessionID),
			}
		}
		return nil, &RepositoryError{
			Code:    "DATABASE_ERROR",
			Message: "Failed to create session",
			Detail:  err.Error(),
		}
	}

	// Commit to database first
	err = dbTx.Commit().Error
	if err != nil {
		return nil, &RepositoryError{
			Code:    "DATABASE_ERROR",
			Message: "Failed to commit database transaction",
			Detail:  err.Error(),
		}
	}

	// Now run L1 BFT consensus
	consensusResult, repoErr := r.RunConsensus(context.Background(), commitReq)
	if repoErr != nil {
		// Rollback session if consensus fails
		r.db.Delete(&session)
		return nil, repoErr
	}

	// Update session with transaction hash and create transaction record
	dbTx = r.db.Begin()

	session.TxHash = &consensusResult.TxHash
	err = dbTx.Save(&session).Error
	if err != nil {
		dbTx.Rollback()
		return nil, &RepositoryError{
			Code:    "DATABASE_ERROR",
			Message: "Failed to update session with tx hash",
			Detail:  err.Error(),
		}
	}

	// Create transaction record
	transaction := models.Transaction{
		TxHash:      consensusResult.TxHash,
		SessionID:   commitReq.SessionID,
		ShardID:     commitReq.ShardID,
		ClientGroup: commitReq.ClientGroup,
		BlockHeight: consensusResult.BlockHeight,
		Status:      "confirmed",
		Timestamp:   time.Now(),
	}

	err = dbTx.Create(&transaction).Error
	if err != nil {
		dbTx.Rollback()
		return nil, &RepositoryError{
			Code:    "DATABASE_ERROR",
			Message: "Failed to create transaction record",
			Detail:  err.Error(),
		}
	}

	err = dbTx.Commit().Error
	if err != nil {
		return nil, &RepositoryError{
			Code:    "DATABASE_ERROR",
			Message: "Failed to commit final transaction",
			Detail:  err.Error(),
		}
	}

	return &transaction, nil
}

// RunConsensus submits data to L1 BFT consensus
func (r *Repository) RunConsensus(ctx context.Context, payload ConsensusPayload) (*ConsensusResult, *RepositoryError) {
	// Serialize the payload
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, &RepositoryError{
			Code:    "SERIALIZATION_ERROR",
			Message: "Failed to serialize consensus payload",
			Detail:  err.Error(),
		}
	}

	// Create consensus transaction
	consensusTx := cmttypes.Tx(payloadBytes)

	// Use a channel for async consensus
	done := make(chan struct {
		result *cmtrpctypes.ResultBroadcastTxCommit
		err    error
	}, 1)

	go func() {
		result, err := r.rpcClient.BroadcastTxCommit(ctx, consensusTx)
		done <- struct {
			result *cmtrpctypes.ResultBroadcastTxCommit
			err    error
		}{result, err}
	}()

	// Wait for consensus result
	select {
	case <-ctx.Done():
		return nil, &RepositoryError{
			Code:    "CONSENSUS_TIMEOUT",
			Message: "Consensus operation timed out",
			Detail:  ctx.Err().Error(),
		}
	case result := <-done:
		if result.err != nil {
			return nil, &RepositoryError{
				Code:    "CONSENSUS_ERROR",
				Message: "Failed to commit to blockchain",
				Detail:  result.err.Error(),
			}
		}

		if result.result.CheckTx.Code != 0 {
			return nil, &RepositoryError{
				Code:    "CONSENSUS_ERROR",
				Message: "Blockchain rejected transaction",
				Detail:  fmt.Sprintf("CheckTx code: %d", result.result.CheckTx.Code),
			}
		}

		return &ConsensusResult{
			TxHash:      hex.EncodeToString(result.result.Hash),
			BlockHeight: result.result.Height,
			Code:        result.result.CheckTx.Code,
		}, nil
	}
}

// Cross-Shard Query Methods

// GetSessionsByClientGroup retrieves all sessions for a client group across shards
func (r *Repository) GetSessionsByClientGroup(clientGroup string) ([]models.Session, *RepositoryError) {
	var sessions []models.Session
	err := r.db.Preload("Shard").Preload("Transaction").
		Where("client_group = ?", clientGroup).Find(&sessions).Error

	if err != nil {
		return nil, &RepositoryError{
			Code:    "DATABASE_ERROR",
			Message: "Failed to query sessions",
			Detail:  err.Error(),
		}
	}

	return sessions, nil
}

// GetSessionsByShard retrieves all sessions from a specific shard
func (r *Repository) GetSessionsByShard(shardID string) ([]models.Session, *RepositoryError) {
	var sessions []models.Session
	err := r.db.Preload("Shard").Preload("Transaction").
		Where("shard_id = ?", shardID).Find(&sessions).Error

	if err != nil {
		return nil, &RepositoryError{
			Code:    "DATABASE_ERROR",
			Message: "Failed to query sessions by shard",
			Detail:  err.Error(),
		}
	}

	return sessions, nil
}

// GetTransactionByHash retrieves transaction by hash (cross-shard)
func (r *Repository) GetTransactionByHash(txHash string) (*models.Transaction, *RepositoryError) {
	var transaction models.Transaction
	err := r.db.Preload("Session").Preload("Shard").
		Where("tx_hash = ?", txHash).First(&transaction).Error

	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, &RepositoryError{
				Code:    "TRANSACTION_NOT_FOUND",
				Message: "Transaction not found",
				Detail:  fmt.Sprintf("Transaction with hash %s not found", txHash),
			}
		}
		return nil, &RepositoryError{
			Code:    "DATABASE_ERROR",
			Message: "Failed to query transaction",
			Detail:  err.Error(),
		}
	}

	return &transaction, nil
}

// GetAllShards retrieves all registered shards
func (r *Repository) GetAllShards() ([]models.ShardInfo, *RepositoryError) {
	var shards []models.ShardInfo

	err := r.db.Where("status = ?", "active").Find(&shards).Error
	if err != nil {
		return nil, &RepositoryError{
			Code:   "DATABASE_ERROR",
			Detail: fmt.Sprintf("Failed to retrieve shards: %v", err),
		}
	}

	return shards, nil
}
