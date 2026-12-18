package app

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	bolt "go.etcd.io/bbolt"
)

var (
	bucketSuppliers = []byte("suppliers")
	bucketCouriers  = []byte("couriers")
	bucketPackages  = []byte("packages")
	bucketSessions  = []byte("sessions")
	bucketTxLog     = []byte("tx_log")
	bucketMeta      = []byte("meta")

	keyLastExecSeq = []byte("last_exec_seq")
)

var (
	// ErrNotFound indicates a requested entity does not exist in the store.
	ErrNotFound = errors.New("not found")
)

// Store persists deterministic PBFT application state inside a single bbolt file.
type Store struct {
	db     *bolt.DB
	dbPath string
}

// OpenStore opens (or creates) the bbolt database at dbPath and seeds initial reference data.
func OpenStore(dbPath string, noSync bool) (*Store, error) {
	dir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("create db directory %s: %w", dir, err)
	}

	db, err := bolt.Open(dbPath, 0600, &bolt.Options{
		Timeout: 5 * time.Second,
		NoSync:  noSync,
	})
	if err != nil {
		return nil, fmt.Errorf("open bbolt db %s: %w", dbPath, err)
	}

	store := &Store{
		db:     db,
		dbPath: dbPath,
	}

	if err := store.initBuckets(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := store.Seed(); err != nil {
		_ = db.Close()
		return nil, err
	}

	return store, nil
}

// Close closes the underlying bbolt database.
func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DBPath returns the filesystem path of the bbolt database file.
func (s *Store) DBPath() string {
	return s.dbPath
}

func (s *Store) initBuckets() error {
	return s.db.Update(func(tx *bolt.Tx) error {
		buckets := [][]byte{
			bucketSuppliers,
			bucketCouriers,
			bucketPackages,
			bucketSessions,
			bucketTxLog,
			bucketMeta,
		}
		for _, b := range buckets {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return fmt.Errorf("create bucket %s: %w", string(b), err)
			}
		}
		return nil
	})
}

// Seed populates initial suppliers, couriers, and packages matching layer-2/repository/repository.go.
// It is idempotent so every replica starts with identical deterministic state.
func (s *Store) Seed() error {
	return s.db.Update(func(tx *bolt.Tx) error {
		supBucket := tx.Bucket(bucketSuppliers)
		if supBucket.Stats().KeyN > 0 {
			return nil
		}

		suppliers := []Supplier{
			{ID: "SUP-001", Name: "Acme Electronics", Country: "Japan"},
			{ID: "SUP-002", Name: "Global Tech Supply", Country: "Taiwan"},
			{ID: "SUP-003", Name: "Premium Parts Co", Country: "Germany"},
		}
		for _, sup := range suppliers {
			raw, err := json.Marshal(sup)
			if err != nil {
				return err
			}
			if err := supBucket.Put([]byte(sup.ID), raw); err != nil {
				return err
			}
		}

		curBucket := tx.Bucket(bucketCouriers)
		couriers := []Courier{
			{ID: "CUR-001", Name: "FastShip Express"},
			{ID: "CUR-002", Name: "Global Logistics"},
			{ID: "CUR-003", Name: "Quick Delivery Co"},
		}
		for _, cur := range couriers {
			raw, err := json.Marshal(cur)
			if err != nil {
				return err
			}
			if err := curBucket.Put([]byte(cur.ID), raw); err != nil {
				return err
			}
		}

		pkgBucket := tx.Bucket(bucketPackages)
		packages := []Package{
			{
				ID:         "PKG-001",
				Signature:  "sig_acme_electronics_001",
				SupplierID: "SUP-001",
				Status:     "pending",
				Supplier:   &suppliers[0],
				Items: []Item{
					{ID: "ITEM-001", PackageID: "PKG-001", Description: "Microcontroller Unit", Quantity: 100},
					{ID: "ITEM-002", PackageID: "PKG-001", Description: "LED Display Module", Quantity: 50},
				},
			},
			{
				ID:         "PKG-002",
				Signature:  "sig_global_tech_002",
				SupplierID: "SUP-002",
				Status:     "pending",
				Supplier:   &suppliers[1],
				Items: []Item{
					{ID: "ITEM-003", PackageID: "PKG-002", Description: "Power Supply Unit", Quantity: 25},
					{ID: "ITEM-004", PackageID: "PKG-002", Description: "Circuit Board", Quantity: 75},
				},
			},
		}
		for _, pkg := range packages {
			raw, err := json.Marshal(pkg)
			if err != nil {
				return err
			}
			if err := pkgBucket.Put([]byte(pkg.ID), raw); err != nil {
				return err
			}
		}

		return nil
	})
}

// GetPackage retrieves a catalog package by ID.
func (s *Store) GetPackage(packageID string) (*Package, error) {
	var pkg Package
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bucketPackages).Get([]byte(packageID))
		if raw == nil {
			return ErrNotFound
		}
		return json.Unmarshal(raw, &pkg)
	})
	if err != nil {
		return nil, err
	}
	return &pkg, nil
}

// GetCourier retrieves a courier by ID.
func (s *Store) GetCourier(courierID string) (*Courier, error) {
	var cur Courier
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bucketCouriers).Get([]byte(courierID))
		if raw == nil {
			return ErrNotFound
		}
		return json.Unmarshal(raw, &cur)
	})
	if err != nil {
		return nil, err
	}
	return &cur, nil
}

// GetSession retrieves a session by ID.
func (s *Store) GetSession(sessionID string) (*Session, error) {
	var sess Session
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bucketSessions).Get([]byte(sessionID))
		if raw == nil {
			return ErrNotFound
		}
		return json.Unmarshal(raw, &sess)
	})
	if err != nil {
		return nil, err
	}
	return &sess, nil
}

// SaveSessionAndTxLog atomically persists an updated/created session (optional)
// and appends the ordered TxLogEntry + last_exec_seq in a single bbolt transaction.
func (s *Store) SaveSessionAndTxLog(sess *Session, entry *TxLogEntry) error {
	return s.db.Update(func(tx *bolt.Tx) error {
		if sess != nil {
			sessBytes, err := json.Marshal(sess)
			if err != nil {
				return fmt.Errorf("marshal session %s: %w", sess.ID, err)
			}
			if err := tx.Bucket(bucketSessions).Put([]byte(sess.ID), sessBytes); err != nil {
				return fmt.Errorf("put session %s: %w", sess.ID, err)
			}
		}

		if entry != nil {
			var seqKey [8]byte
			binary.BigEndian.PutUint64(seqKey[:], entry.Seq)
			entryBytes, err := json.Marshal(entry)
			if err != nil {
				return fmt.Errorf("marshal tx log seq %d: %w", entry.Seq, err)
			}
			if err := tx.Bucket(bucketTxLog).Put(seqKey[:], entryBytes); err != nil {
				return fmt.Errorf("put tx log seq %d: %w", entry.Seq, err)
			}
			if err := tx.Bucket(bucketMeta).Put(keyLastExecSeq, seqKey[:]); err != nil {
				return fmt.Errorf("put last_exec_seq: %w", err)
			}
		}
		return nil
	})
}

// LastExecSeq returns the highest sequence number persisted in bbolt.
func (s *Store) LastExecSeq() (uint64, error) {
	var seq uint64
	err := s.db.View(func(tx *bolt.Tx) error {
		raw := tx.Bucket(bucketMeta).Get(keyLastExecSeq)
		if len(raw) == 8 {
			seq = binary.BigEndian.Uint64(raw)
		}
		return nil
	})
	return seq, err
}

// TxLogEntries returns the committed shard-local ledger view in ascending sequence order.
func (s *Store) TxLogEntries() ([]TxLogEntry, error) {
	entries := make([]TxLogEntry, 0)
	err := s.db.View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(bucketTxLog)
		if bucket == nil { return nil }
		return bucket.ForEach(func(_, raw []byte) error {
			var entry TxLogEntry
			if err := json.Unmarshal(raw, &entry); err != nil { return err }
			entries = append(entries, entry)
			return nil
		})
	})
	if err != nil { return nil, err }
	sort.Slice(entries, func(i, j int) bool { return entries[i].Seq < entries[j].Seq })
	return entries, nil
}

// GetStorageStats reports both raw serialized logical state size (sessions, packages,
// committed tx log) and physical bbolt file size on disk.
func (s *Store) GetStorageStats() (StorageStats, error) {
	var stats StorageStats

	err := s.db.View(func(tx *bolt.Tx) error {
		if b := tx.Bucket(bucketSessions); b != nil {
			_ = b.ForEach(func(k, v []byte) error {
				stats.SessionBytes += int64(len(v))
				stats.SessionCount++
				return nil
			})
		}
		if b := tx.Bucket(bucketPackages); b != nil {
			_ = b.ForEach(func(k, v []byte) error {
				stats.PackageBytes += int64(len(v))
				stats.PackageCount++
				return nil
			})
		}
		if b := tx.Bucket(bucketTxLog); b != nil {
			_ = b.ForEach(func(k, v []byte) error {
				stats.TxLogBytes += int64(len(v))
				stats.TxLogCount++
				return nil
			})
		}
		return nil
	})
	if err != nil {
		return StorageStats{}, err
	}

	stats.LogicalStateBytes = stats.SessionBytes + stats.PackageBytes + stats.TxLogBytes

	fi, statErr := os.Stat(s.dbPath)
	if statErr == nil {
		stats.DiskBytes = fi.Size()
	}

	return stats, nil
}
