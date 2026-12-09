package model

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func createReserveTestUser(t *testing.T, quota int) User {
	t.Helper()
	user := User{
		Username:    "reserve-user-" + common.GetRandomString(6),
		Password:    "unused-password-hash",
		Role:        common.RoleCommonUser,
		Status:      common.UserStatusEnabled,
		Group:       "default",
		AuthVersion: 1,
		Quota:       quota,
		AffCode:     "reserve-aff-" + common.GetRandomString(8),
	}
	require.NoError(t, DB.Create(&user).Error)
	return user
}

func createReserveTestToken(t *testing.T, remainQuota int) Token {
	t.Helper()
	token := Token{
		UserId:      1,
		Key:         "reserve-token-" + common.GetRandomString(8),
		Name:        "reserve-test",
		Status:      common.TokenStatusEnabled,
		ExpiredTime: -1,
		RemainQuota: remainQuota,
	}
	require.NoError(t, token.Insert())
	return token
}

func getUserQuotaFromDB(t *testing.T, id int) int {
	t.Helper()
	var user User
	require.NoError(t, DB.Select("quota").First(&user, id).Error)
	return user.Quota
}

func getTokenFromDB(t *testing.T, id int) Token {
	t.Helper()
	var token Token
	require.NoError(t, DB.First(&token, id).Error)
	return token
}

func resetBatchUpdateTestState(t *testing.T) {
	t.Helper()
	oldBatchEnabled := common.BatchUpdateEnabled
	common.BatchUpdateEnabled = false
	batchUpdateFlushLock.Lock()
	batchUpdateSnapshot, batchUpdatePending = nil, nil
	batchUpdateCursor = QuotaBatch{}
	batchUpdateUpper = QuotaBatch{}
	batchUpdateFlushLock.Unlock()
	for i := range BatchUpdateTypeCount {
		batchUpdateLocks[i].Lock()
		batchUpdateStores[i] = make(map[int]int)
		batchUpdateLocks[i].Unlock()
	}
	t.Cleanup(func() {
		common.BatchUpdateEnabled = oldBatchEnabled
		batchUpdateFlushLock.Lock()
		batchUpdateSnapshot, batchUpdatePending = nil, nil
		batchUpdateCursor = QuotaBatch{}
		batchUpdateUpper = QuotaBatch{}
		batchUpdateFlushLock.Unlock()
		for i := range BatchUpdateTypeCount {
			batchUpdateLocks[i].Lock()
			batchUpdateStores[i] = make(map[int]int)
			batchUpdateLocks[i].Unlock()
		}
	})
}

func TestTryReserveQuotaWithoutRedis(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)

	user := createReserveTestUser(t, 100)
	reserved, err := TryReserveUserQuota(user.Id, 60)
	require.NoError(t, err)
	assert.True(t, reserved)
	assert.Equal(t, 40, getUserQuotaFromDB(t, user.Id))

	reserved, err = TryReserveUserQuota(user.Id, 41)
	require.NoError(t, err)
	assert.False(t, reserved)
	assert.Equal(t, 40, getUserQuotaFromDB(t, user.Id))

	token := createReserveTestToken(t, 80)
	reserved, err = TryReserveTokenQuota(token.Id, token.Key, 25, false)
	require.NoError(t, err)
	assert.True(t, reserved)
	reloaded := getTokenFromDB(t, token.Id)
	assert.Equal(t, 55, reloaded.RemainQuota)
	assert.Equal(t, 25, reloaded.UsedQuota)

	reserved, err = TryReserveTokenQuota(token.Id, token.Key, 56, false)
	require.NoError(t, err)
	assert.False(t, reserved)
	assert.Equal(t, 55, getTokenFromDB(t, token.Id).RemainQuota)
}

func TestRedisBatchReserveNeverFallsBackToStaleDatabaseBalance(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)
	useUserCacheMiniRedis(t)
	common.BatchUpdateEnabled = true

	user := createReserveTestUser(t, 10)
	reserved, err := TryReserveUserQuota(user.Id, 8)
	require.NoError(t, err)
	assert.True(t, reserved)
	assert.Equal(t, 10, getUserQuotaFromDB(t, user.Id), "batch delta is not flushed yet")

	reserved, err = TryReserveUserQuota(user.Id, 3)
	require.NoError(t, err)
	assert.False(t, reserved, "stale DB balance must not authorize a second spend")
	cachedUser, err := GetUserCache(user.Id)
	require.NoError(t, err)
	assert.Equal(t, 2, cachedUser.Quota)

	token := createReserveTestToken(t, 9)
	reserved, err = TryReserveTokenQuota(token.Id, token.Key, 7, false)
	require.NoError(t, err)
	assert.True(t, reserved)
	reserved, err = TryReserveTokenQuota(token.Id, token.Key, 3, false)
	require.NoError(t, err)
	assert.False(t, reserved)
	assert.Equal(t, 9, getTokenFromDB(t, token.Id).RemainQuota)

	previousInterval := common.BatchUpdateInterval
	common.BatchUpdateInterval = 3600
	t.Cleanup(func() { common.BatchUpdateInterval = previousInterval })
	stop := InitBatchUpdater()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, stop(ctx))
	require.NoError(t, stop(ctx), "a second stop must not reapply the deltas")
	assert.Equal(t, 2, getUserQuotaFromDB(t, user.Id))
	reloadedToken := getTokenFromDB(t, token.Id)
	assert.Equal(t, 2, reloadedToken.RemainQuota)
	assert.Equal(t, 7, reloadedToken.UsedQuota)
}

func TestBatchUpdateAccumulatesTwoMaximumRequestCharges(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)
	common.BatchUpdateEnabled = true

	user := createReserveTestUser(t, common.MaxQuota*2+100)
	require.NoError(t, DecreaseUserQuota(user.Id, common.MaxQuota, false))
	require.NoError(t, DecreaseUserQuota(user.Id, common.MaxQuota, false))

	batchUpdate()
	assert.Equal(t, 100, getUserQuotaFromDB(t, user.Id))
}

func TestBatchUpdateRetriesFailedChargesDatabaseMatrix(t *testing.T) {
	t.Setenv("SATELLITE_ROLE", "primary")
	previousRedis := common.RedisEnabled
	common.RedisEnabled = false
	t.Cleanup(func() { common.RedisEnabled = previousRedis })
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(filepath.Join(t.TempDir(), "quota-batch.db") + "?_pragma=busy_timeout(5000)")
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN is not configured")
				}
				driver = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN is not configured")
				}
				driver = postgres.Open(dsn)
			}
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "batch_retry_test_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(4)
			previousDB, previousType := DB, common.MainDatabaseType()
			DB = db
			common.SetMainDatabaseType(common.DatabaseType(dialect))
			initCol()
			t.Cleanup(func() {
				DB = previousDB
				common.SetMainDatabaseType(previousType)
				initCol()
				assert.NoError(t, db.Migrator().DropTable(&QuotaBatch{}, &Token{}, &User{}, &Channel{}))
				assert.NoError(t, sqlDB.Close())
			})
			recorder := &migrationSQLRecorder{}
			migration := db.Session(&gorm.Session{Logger: recorder})
			// Fresh receipt storage and its second startup must be stable.
			require.NoError(t, migration.AutoMigrate(&QuotaBatch{}))
			recorder.reset()
			require.NoError(t, migration.AutoMigrate(&QuotaBatch{}))
			require.Empty(t, recorder.schemaMutations(), "fresh repeat migration must not change columns or indexes")
			require.NoError(t, db.Migrator().DropTable(&QuotaBatch{}))
			require.NoError(t, db.AutoMigrate(&User{}, &Token{}, &Channel{}))
			// The released schema has these accounts but no batch receipts.
			// Add the table, repeat startup, and preserve data and key uniqueness.
			legacy := createReserveTestUser(t, 123)
			legacyToken := createReserveTestToken(t, 456)
			require.False(t, db.Migrator().HasTable(&QuotaBatch{}))
			require.NoError(t, migration.AutoMigrate(&QuotaBatch{}))
			recorder.reset()
			require.NoError(t, migration.AutoMigrate(&QuotaBatch{}))
			require.Empty(t, recorder.schemaMutations(), "upgrade repeat migration must not change columns or indexes")
			require.Equal(t, 123, getUserQuotaFromDB(t, legacy.Id))
			require.Equal(t, 456, getTokenFromDB(t, legacyToken.Id).RemainQuota)
			require.Error(t, db.Create(&Token{Key: legacyToken.Key, UserId: legacy.Id}).Error)
			require.True(t, db.Migrator().HasIndex(&QuotaBatch{}, "idx_quota_batch_pending"))
			query := "SELECT version()"
			if dialect == "sqlite" {
				query = "SELECT sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(query).Scan(&version).Error)
			t.Logf("database version: %s", version)

			for _, failedEntity := range []string{"users", "tokens", "channels"} {
				t.Run(failedEntity, func(t *testing.T) {
					resetBatchUpdateTestState(t)
					common.BatchUpdateEnabled = true
					user := createReserveTestUser(t, 100)
					token := createReserveTestToken(t, 100)
					require.NoError(t, db.Model(&token).Update("user_id", user.Id).Error)
					channel := Channel{Name: "batch-retry", Key: "unused-upstream-key"}
					require.NoError(t, db.Create(&channel).Error)
					require.NoError(t, DecreaseUserQuota(user.Id, 20, false))
					require.NoError(t, DecreaseTokenQuota(token.Id, token.Key, 20))
					UpdateUserUsedQuotaAndRequestCount(user.Id, 20)
					UpdateChannelUsedQuota(channel.Id, 20)

					// Reject one entity's write before execution; the next flush
					// must recover it without replaying any successful entity.
					injected := 0
					const callback = "test:batch_quota_write_failure"
					require.NoError(t, db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
						if tx.Statement.Table == "batch_retry_test_"+failedEntity {
							injected++
							tx.AddError(errors.New("injected batch quota write failure"))
						}
					}))
					t.Cleanup(func() { assert.NoError(t, db.Callback().Update().Remove(callback)) })
					require.Error(t, batchUpdate())
					require.Positive(t, injected, "the intended write must actually fail")
					require.NoError(t, db.Callback().Update().Remove(callback))
					switch failedEntity {
					case "users":
						require.NoError(t, db.First(&user, user.Id).Error)
						assert.Equal(t, 100, user.Quota)
						assert.Zero(t, user.UsedQuota)
						assert.Zero(t, user.RequestCount)
					case "tokens":
						token = getTokenFromDB(t, token.Id)
						assert.Equal(t, 100, token.RemainQuota)
						assert.Zero(t, token.UsedQuota)
					case "channels":
						require.NoError(t, db.First(&channel, channel.Id).Error)
						assert.Zero(t, channel.UsedQuota)
					}
					// Failure after any earlier entity update rolls back the
					// whole small batch and its applied marker.
					require.Equal(t, 100, getUserQuotaFromDB(t, user.Id))
					require.Equal(t, 100, getTokenFromDB(t, token.Id).RemainQuota)
					require.NoError(t, db.First(&channel, channel.Id).Error)
					require.Zero(t, channel.UsedQuota)

					// No new requests are queued. Retry and an additional flush
					// must persist the original charge exactly once.
					for flush := 2; flush <= 3; flush++ {
						require.NoError(t, batchUpdate())
						require.NoError(t, db.First(&user, user.Id).Error)
						token = getTokenFromDB(t, token.Id)
						require.NoError(t, db.First(&channel, channel.Id).Error)
						assert.Equal(t, 80, user.Quota, "flush %d: wallet charge", flush)
						assert.Equal(t, 20, user.UsedQuota, "flush %d: user consumption", flush)
						assert.Equal(t, 1, user.RequestCount, "flush %d: request count", flush)
						assert.Equal(t, 80, token.RemainQuota, "flush %d: token balance", flush)
						assert.Equal(t, 20, token.UsedQuota, "flush %d: token consumption", flush)
						assert.Equal(t, int64(20), channel.UsedQuota, "flush %d: channel consumption", flush)
					}
				})
			}
			testQuotaBatchRecovery(t, db)
			testQuotaBatchPartitionRecovery(t, db)
			testQuotaBatchDrainRecovery(t, db)
		})
	}
}

// Wrap a real transaction: Commit reaches the database, but its caller sees a
// failed acknowledgement. This is deliberately different from a rolled-back SQL.
type quotaBatchCommitFault struct {
	gorm.ConnPool
	fail atomic.Bool
}

func (pool *quotaBatchCommitFault) BeginTx(ctx context.Context, options *sql.TxOptions) (gorm.ConnPool, error) {
	beginner, ok := pool.ConnPool.(gorm.TxBeginner)
	if !ok {
		return nil, errors.New("quota batch fixture requires a transactional connection")
	}
	tx, err := beginner.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return &quotaBatchCommitFaultTx{ConnPool: tx, tx: tx, fail: &pool.fail}, nil
}

type quotaBatchCommitFaultTx struct {
	gorm.ConnPool
	tx   *sql.Tx
	fail *atomic.Bool
}

func (tx *quotaBatchCommitFaultTx) Commit() error {
	if err := tx.tx.Commit(); err != nil {
		return err
	}
	if tx.fail.CompareAndSwap(true, false) {
		return errors.New("injected lost COMMIT acknowledgement")
	}
	return nil
}

func (tx *quotaBatchCommitFaultTx) Rollback() error { return tx.tx.Rollback() }

func testQuotaBatchRecovery(t *testing.T, db *gorm.DB) {
	for _, phase := range []string{"intent_ack", "apply_ack", "restart", "restart_disabled", "invalid_page_fairness", "continuous_enqueue_fairness", "concurrent", "payload_conflict", "deleted", "deleted_token", "missing_identifier", "negative_balance", "credit", "large_usage", "overflow", "zero_delta", "shutdown_failure"} {
		t.Run(phase, func(t *testing.T) {
			resetBatchUpdateTestState(t)
			common.BatchUpdateEnabled = true
			user := createReserveTestUser(t, 100)
			stores := make([]map[int]int, BatchUpdateTypeCount)
			for i := range stores {
				stores[i] = make(map[int]int)
			}
			stores[BatchUpdateTypeUserQuota][user.Id] = -20
			stores[BatchUpdateTypeUsedQuota][user.Id] = 20
			stores[BatchUpdateTypeRequestCount][user.Id] = 1
			var token Token
			var channel Channel
			switch phase {
			case "deleted_token", "credit":
				token = createReserveTestToken(t, 100)
				require.NoError(t, db.Model(&token).Update("user_id", user.Id).Error)
				stores[BatchUpdateTypeTokenQuota][token.Id] = -20
				if phase == "credit" {
					channel = Channel{Name: "batch-credit", Key: "unused-upstream-key"}
					require.NoError(t, db.Create(&channel).Error)
					stores[BatchUpdateTypeChannelUsedQuota][channel.Id] = -20
					stores[BatchUpdateTypeTokenQuota][token.Id] = 20
					stores[BatchUpdateTypeUserQuota][user.Id] = 20
					stores[BatchUpdateTypeUsedQuota][user.Id] = -20
					stores[BatchUpdateTypeRequestCount][user.Id] = 0
				}
			case "negative_balance":
				stores[BatchUpdateTypeUserQuota][user.Id] = -150
				stores[BatchUpdateTypeUsedQuota][user.Id] = 150
			case "missing_identifier":
				stores[BatchUpdateTypeChannelUsedQuota][0] = 20
			case "large_usage":
				require.NoError(t, db.Model(&user).Update("used_quota", math.MaxInt-1).Error)
				stores[BatchUpdateTypeUsedQuota][user.Id] = 1
			case "overflow":
				require.NoError(t, db.Model(&user).Update("quota", math.MaxInt).Error)
				stores[BatchUpdateTypeUserQuota][user.Id] = 1
			}
			if phase == "zero_delta" {
				stores[BatchUpdateTypeUserQuota][user.Id] = 0
				stores[BatchUpdateTypeUsedQuota][user.Id] = 0
				stores[BatchUpdateTypeRequestCount][user.Id] = 0
			}
			batches, err := newQuotaBatches(stores)
			require.NoError(t, err)
			require.Len(t, batches, 1)
			batch := batches[0]
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if phase == "continuous_enqueue_fairness" {
				batch.CreatedAt = 1
				require.NoError(t, persistQuotaBatch(ctx, batch))
				const callback = "test:batch-old-transient-failure"
				require.NoError(t, db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
					if tx.Statement.Table == "batch_retry_test_users" {
						tx.AddError(errors.New("injected old batch transient failure"))
					}
				}))
				t.Cleanup(func() { assert.NoError(t, db.Callback().Update().Remove(callback)) })
				require.ErrorContains(t, batchUpdate(), "old batch transient failure")
				require.Equal(t, 100, getUserQuotaFromDB(t, user.Id))
				require.NoError(t, db.Callback().Update().Remove(callback))
				later := createReserveTestUser(t, 100)
				for range 3 {
					addNewRecord(BatchUpdateTypeUserQuota, later.Id, -1)
					require.NoError(t, batchUpdate())
				}
				require.Equal(t, 80, getUserQuotaFromDB(t, user.Id), "new requests must not indefinitely defer an older failed charge")
				require.NoError(t, flushQuotaBatches(ctx, true))
				require.Equal(t, 97, getUserQuotaFromDB(t, later.Id))
				require.Equal(t, 80, getUserQuotaFromDB(t, user.Id))
				return
			}
			if phase == "invalid_page_fairness" {
				invalidIDs := make([]string, quotaBatchSize)
				t.Cleanup(func() {
					assert.NoError(t, db.Where("id IN ?", invalidIDs).Delete(&QuotaBatch{}).Error)
				})
				for i := range quotaBatchSize {
					invalid := batch
					invalid.ID, invalid.CreatedAt, invalid.PayloadHash = fmt.Sprintf("invalid-%02d", i), 1, "invalid"
					invalidIDs[i] = invalid.ID
					require.NoError(t, persistQuotaBatch(ctx, invalid))
				}
				batch.CreatedAt = 2
				require.NoError(t, persistQuotaBatch(ctx, batch))
				require.ErrorContains(t, batchUpdate(), "checksum mismatch")
				require.Equal(t, 100, getUserQuotaFromDB(t, user.Id))
				require.NoError(t, batchUpdate())
				require.Equal(t, 80, getUserQuotaFromDB(t, user.Id))
				var pendingCount int64
				require.NoError(t, db.Model(&QuotaBatch{}).Where("applied = ?", false).Count(&pendingCount).Error)
				assert.Equal(t, int64(quotaBatchSize), pendingCount)
				require.ErrorContains(t, batchUpdate(), "checksum mismatch", "rotation must revisit failures without reapplying the valid charge")
				require.Equal(t, 80, getUserQuotaFromDB(t, user.Id))
				require.ErrorContains(t, flushQuotaBatches(ctx, true), "checksum mismatch", "shutdown must not skip failures behind the background cursor")
				return
			}
			if phase == "intent_ack" || phase == "apply_ack" {
				fault := &quotaBatchCommitFault{ConnPool: db.ConnPool}
				wrapped := db.Session(&gorm.Session{Context: ctx, NewDB: true})
				wrapped.ConnPool, wrapped.Statement.ConnPool = fault, fault
				DB = wrapped
				t.Cleanup(func() { DB = db })
				if phase == "intent_ack" {
					batchUpdatePending = batches
					fault.fail.Store(true)
					require.ErrorContains(t, batchUpdate(), "lost COMMIT")
					var pending []QuotaBatch
					require.NoError(t, db.Where("applied = ?", false).Find(&pending).Error)
					require.Len(t, pending, 1)
					require.Equal(t, batch.ID, pending[0].ID)
					require.Equal(t, 100, getUserQuotaFromDB(t, user.Id))
					require.NoError(t, batchUpdate())
				} else {
					require.NoError(t, persistQuotaBatch(ctx, batch))
					fault.fail.Store(true)
					require.ErrorContains(t, applyQuotaBatch(ctx, batch), "lost COMMIT")
					require.Equal(t, 80, getUserQuotaFromDB(t, user.Id), "the failed ACK followed a real commit")
				}
			} else {
				require.NoError(t, persistQuotaBatch(ctx, batch))
			}
			switch phase {
			case "restart", "restart_disabled":
				// Discard all process-local work; only the persisted intent can
				// explain recovery when the new worker starts without requests.
				batchUpdatePending, batchUpdateSnapshot = nil, nil
				batchUpdateCursor = QuotaBatch{}
				batchUpdateUpper = QuotaBatch{}
				if phase == "restart_disabled" {
					common.BatchUpdateEnabled = false
				}
				oldInterval := common.BatchUpdateInterval
				common.BatchUpdateInterval = 3600
				t.Cleanup(func() { common.BatchUpdateInterval = oldInterval })
				require.NoError(t, InitBatchUpdater()(ctx))
			case "concurrent":
				firstClaimed, secondStarted, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
				releaseFirst := sync.OnceFunc(func() { close(release) })
				defer releaseFirst()
				var attempts atomic.Int32
				require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:batch-concurrent-before", func(tx *gorm.DB) {
					values, ok := tx.Statement.Dest.(map[string]any)
					if ok && values["applied"] == true && tx.Statement.Table == "batch_retry_test_quota_batches" && attempts.Add(1) == 2 {
						close(secondStarted)
					}
				}))
				require.NoError(t, db.Callback().Update().After("gorm:update").Register("test:batch-concurrent-after", func(tx *gorm.DB) {
					values, ok := tx.Statement.Dest.(map[string]any)
					if ok && values["applied"] == true && tx.Statement.Table == "batch_retry_test_quota_batches" && tx.RowsAffected == 1 {
						close(firstClaimed)
						select {
						case <-release:
						case <-ctx.Done():
							tx.AddError(ctx.Err())
						}
					}
				}))
				t.Cleanup(func() {
					assert.NoError(t, db.Callback().Update().Remove("test:batch-concurrent-before"))
					assert.NoError(t, db.Callback().Update().Remove("test:batch-concurrent-after"))
				})
				results := make(chan error, 2)
				go func() { results <- applyQuotaBatch(ctx, batch) }()
				select {
				case <-firstClaimed:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				go func() { results <- applyQuotaBatch(ctx, batch) }()
				select {
				case <-secondStarted:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				releaseFirst()
				require.NoError(t, <-results)
				require.NoError(t, <-results)
			case "payload_conflict":
				other := batch
				other.PayloadHash = "different-payload"
				require.ErrorContains(t, persistQuotaBatch(ctx, other), "different payload")
				require.ErrorContains(t, applyQuotaBatch(ctx, other), "different payload")
				require.Equal(t, 100, getUserQuotaFromDB(t, user.Id))
			case "deleted":
				require.NoError(t, db.Delete(&user).Error)
			case "deleted_token":
				require.NoError(t, db.Delete(&token).Error)
			case "overflow":
				require.Error(t, applyQuotaBatch(ctx, batch))
				require.Equal(t, math.MaxInt, getUserQuotaFromDB(t, user.Id))
				var receipt QuotaBatch
				require.NoError(t, db.First(&receipt, "id = ?", batch.ID).Error)
				assert.False(t, receipt.Applied)
				assert.Equal(t, batch.Payload, receipt.Payload, "failed intent must remain recoverable")
				require.NoError(t, db.Delete(&receipt).Error)
				return
			case "shutdown_failure":
				require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:batch-stop-failure", func(tx *gorm.DB) {
					if tx.Statement.Table == "batch_retry_test_users" {
						tx.AddError(errors.New("injected shutdown write failure"))
					}
				}))
				oldInterval := common.BatchUpdateInterval
				common.BatchUpdateInterval = 3600
				t.Cleanup(func() {
					common.BatchUpdateInterval = oldInterval
					assert.NoError(t, db.Callback().Update().Remove("test:batch-stop-failure"))
				})
				require.ErrorContains(t, InitBatchUpdater()(ctx), "shutdown write failure")
				require.NoError(t, db.Callback().Update().Remove("test:batch-stop-failure"))
			}
			for range 2 {
				require.NoError(t, applyQuotaBatch(ctx, batch))
			}
			var receipt QuotaBatch
			require.NoError(t, db.First(&receipt, "id = ?", batch.ID).Error)
			assert.True(t, receipt.Applied)
			assert.Empty(t, receipt.Payload, "retain a compact receipt, not delivered payloads")
			assert.Equal(t, batch.PayloadHash, receipt.PayloadHash)
			if phase == "deleted" {
				assert.JSONEq(t, fmt.Sprintf(`["user:%d"]`, user.Id), receipt.Skipped)
			} else {
				require.NoError(t, db.First(&user, user.Id).Error)
				switch phase {
				case "zero_delta":
					assert.Equal(t, 100, user.Quota)
					assert.Zero(t, user.UsedQuota)
					assert.Zero(t, user.RequestCount)
				case "negative_balance":
					assert.Equal(t, -50, user.Quota, "settlement may overdraw a wallet")
					assert.Equal(t, 150, user.UsedQuota)
					assert.Equal(t, 1, user.RequestCount)
				case "large_usage":
					assert.Equal(t, 80, user.Quota)
					assert.Equal(t, math.MaxInt, user.UsedQuota, "lifetime usage is not limited to wallet conversion bounds")
					assert.Equal(t, 1, user.RequestCount)
				case "credit":
					assert.Equal(t, 120, user.Quota)
					assert.Equal(t, -20, user.UsedQuota)
					assert.Zero(t, user.RequestCount)
					token = getTokenFromDB(t, token.Id)
					assert.Equal(t, 120, token.RemainQuota)
					assert.Equal(t, -20, token.UsedQuota)
					require.NoError(t, db.First(&channel, channel.Id).Error)
					assert.EqualValues(t, -20, channel.UsedQuota)
				default:
					assert.Equal(t, 80, user.Quota)
					assert.Equal(t, 20, user.UsedQuota)
					assert.Equal(t, 1, user.RequestCount)
				}
				if phase == "deleted_token" {
					assert.JSONEq(t, fmt.Sprintf(`["token:%d"]`, token.Id), receipt.Skipped)
					require.NoError(t, db.Unscoped().First(&token, token.Id).Error)
					assert.Equal(t, 100, token.RemainQuota)
					assert.Zero(t, token.UsedQuota)
				} else if phase == "missing_identifier" {
					assert.JSONEq(t, `["channel:0"]`, receipt.Skipped)
				}
			}
		})
	}
}

func testQuotaBatchPartitionRecovery(t *testing.T, db *gorm.DB) {
	t.Run("partition_restart", func(t *testing.T) {
		resetBatchUpdateTestState(t)
		common.BatchUpdateEnabled = true
		users := make([]User, quotaBatchSize+1)
		for i := range users {
			balance := 100
			if i == quotaBatchSize {
				balance = 1000
			}
			users[i] = createReserveTestUser(t, balance)
			addNewRecord(BatchUpdateTypeUserQuota, users[i].Id, -20)
			UpdateUserUsedQuotaAndRequestCount(users[i].Id, 20)
		}
		require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:batch-partition", func(tx *gorm.DB) {
			values, ok := tx.Statement.Dest.(map[string]any)
			if ok && tx.Statement.Table == "batch_retry_test_users" && values["quota"] == int64(980) {
				tx.AddError(errors.New("injected second batch failure"))
			}
		}))
		t.Cleanup(func() { assert.NoError(t, db.Callback().Update().Remove("test:batch-partition")) })
		require.ErrorContains(t, batchUpdate(), "second batch failure")
		for i := range users {
			var got User
			require.NoError(t, db.First(&got, users[i].Id).Error)
			if i == quotaBatchSize {
				assert.Equal(t, 1000, got.Quota)
				assert.Zero(t, got.UsedQuota)
				assert.Zero(t, got.RequestCount)
			} else {
				assert.Equal(t, 80, got.Quota)
				assert.Equal(t, 20, got.UsedQuota)
				assert.Equal(t, 1, got.RequestCount)
			}
		}
		var pending []QuotaBatch
		require.NoError(t, db.Where("applied = ?", false).Find(&pending).Error)
		require.Len(t, pending, 1)
		batchUpdateSnapshot, batchUpdatePending = nil, nil
		require.NoError(t, db.Callback().Update().Remove("test:batch-partition"))
		for range 2 {
			require.NoError(t, batchUpdate())
		}
		for i := range users {
			var got User
			require.NoError(t, db.First(&got, users[i].Id).Error)
			want := 80
			if i == quotaBatchSize {
				want = 980
			}
			assert.Equal(t, want, got.Quota)
			assert.Equal(t, 20, got.UsedQuota)
			assert.Equal(t, 1, got.RequestCount)
		}
	})
}

func testQuotaBatchDrainRecovery(t *testing.T, db *gorm.DB) {
	for _, queued := range []bool{false, true} {
		name := "shutdown_persist_all_pending"
		if queued {
			name = "shutdown_persist_later_queue"
		}
		t.Run(name, func(t *testing.T) {
			resetBatchUpdateTestState(t)
			user := createReserveTestUser(t, 1000)
			stores := make([]map[int]int, BatchUpdateTypeCount)
			stores[BatchUpdateTypeUserQuota] = map[int]int{user.Id: -1}
			batches, err := newQuotaBatches(stores)
			require.NoError(t, err)
			require.Len(t, batches, 1)
			count := quotaBatchSize + 1
			var later User
			if queued {
				count = 1
				later = createReserveTestUser(t, 100)
				addNewRecord(BatchUpdateTypeUserQuota, later.Id, -7)
			}
			for range count {
				batch := batches[0]
				batch.ID = common.GetUUID()
				batchUpdatePending = append(batchUpdatePending, batch)
			}
			const callback = "test:batch-drain-apply-failure"
			require.NoError(t, db.Callback().Update().Before("gorm:update").Register(callback, func(tx *gorm.DB) {
				if tx.Statement.Table == "batch_retry_test_users" {
					tx.AddError(errors.New("injected drain apply failure"))
				}
			}))
			t.Cleanup(func() { assert.NoError(t, db.Callback().Update().Remove(callback)) })
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			require.ErrorContains(t, flushQuotaBatches(ctx, true), "drain apply failure")
			require.Empty(t, batchUpdatePending, "graceful exit must persist every pending intent before applying any")
			require.Nil(t, batchUpdateSnapshot)
			for _, store := range batchUpdateStores {
				require.Empty(t, store, "later queued deltas must also survive an apply failure at exit")
			}
			wantPending := count
			if queued {
				wantPending++
			}
			var durable int64
			require.NoError(t, db.Model(&QuotaBatch{}).Where("applied = ?", false).Count(&durable).Error)
			require.EqualValues(t, wantPending, durable)
			// Simulate restart: the database alone must explain every recovery.
			batchUpdatePending, batchUpdateSnapshot = nil, nil
			batchUpdateCursor, batchUpdateUpper = QuotaBatch{}, QuotaBatch{}
			require.NoError(t, db.Callback().Update().Remove(callback))
			for range 2 {
				require.NoError(t, flushQuotaBatches(ctx, true))
			}
			require.Equal(t, 1000-count, getUserQuotaFromDB(t, user.Id))
			if queued {
				require.Equal(t, 93, getUserQuotaFromDB(t, later.Id))
			}
		})
	}
}

func TestBatchUpdateAccumulatorSaturatesOverflow(t *testing.T) {
	resetBatchUpdateTestState(t)

	addNewRecord(BatchUpdateTypeUserQuota, 1, math.MaxInt)
	addNewRecord(BatchUpdateTypeUserQuota, 1, 1)
	batchUpdateLocks[BatchUpdateTypeUserQuota].Lock()
	assert.Equal(t, math.MaxInt, batchUpdateStores[BatchUpdateTypeUserQuota][1])
	batchUpdateLocks[BatchUpdateTypeUserQuota].Unlock()

	batchUpdateLocks[BatchUpdateTypeUserQuota].Lock()
	batchUpdateStores[BatchUpdateTypeUserQuota] = make(map[int]int)
	batchUpdateLocks[BatchUpdateTypeUserQuota].Unlock()
	addNewRecord(BatchUpdateTypeUserQuota, 1, math.MinInt)
	addNewRecord(BatchUpdateTypeUserQuota, 1, -1)
	batchUpdateLocks[BatchUpdateTypeUserQuota].Lock()
	assert.Equal(t, math.MinInt, batchUpdateStores[BatchUpdateTypeUserQuota][1])
	batchUpdateLocks[BatchUpdateTypeUserQuota].Unlock()
}

func TestReserveFallsBackToDatabaseWhenRedisIsUnavailable(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)
	server := useUserCacheMiniRedis(t)

	user := createReserveTestUser(t, 20)
	require.NoError(t, populateUserCache(user))
	server.Close()

	// Redis 故障时降级为数据库条件更新：服务保持可用且不会超扣。
	reserved, err := TryReserveUserQuota(user.Id, 5)
	require.NoError(t, err)
	assert.True(t, reserved)
	assert.Equal(t, 15, getUserQuotaFromDB(t, user.Id))

	reserved, err = TryReserveUserQuota(user.Id, 16)
	require.NoError(t, err)
	assert.False(t, reserved)
	assert.Equal(t, 15, getUserQuotaFromDB(t, user.Id))
}

func TestSynchronousReserveCompensatesCacheWhenPersistenceFails(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)
	useUserCacheMiniRedis(t)

	user := createReserveTestUser(t, 10)
	require.NoError(t, populateUserCache(user))
	require.NoError(t, DB.Delete(&user).Error)

	reserved, err := TryReserveUserQuota(user.Id, 6)
	assert.False(t, reserved)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	cached, cacheErr := cacheGetUserBase(user.Id)
	require.NoError(t, cacheErr)
	assert.Equal(t, 10, cached.Quota)

	token := createReserveTestToken(t, 12)
	_, err = GetTokenByKey(token.Key, true)
	require.NoError(t, err)
	require.NoError(t, DB.Delete(&token).Error)
	reserved, err = TryReserveTokenQuota(token.Id, token.Key, 7, false)
	assert.False(t, reserved)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	cachedToken, cacheErr := cacheGetTokenByKey(token.Key)
	require.NoError(t, cacheErr)
	assert.Equal(t, 12, cachedToken.RemainQuota)
	assert.Zero(t, cachedToken.UsedQuota)
}

func TestTokenCacheInitPreservesLiveQuotaAndFenceBlocksStaleSnapshot(t *testing.T) {
	truncateTables(t)
	resetBatchUpdateTestState(t)
	server := useUserCacheMiniRedis(t)

	token := createReserveTestToken(t, 100)
	loaded, err := GetTokenByKey(token.Key, true)
	require.NoError(t, err)
	stale := *loaded

	result, err := cacheApplyTokenQuotaDelta(token.Id, token.Key, -70)
	require.NoError(t, err)
	require.Equal(t, cacheQuotaOK, result)

	// 已存在的哈希只刷新 TTL：数据库快照不得覆盖已被原子预扣的余额。
	code, err := cacheInitToken(stale)
	require.NoError(t, err)
	assert.Equal(t, 2, code)
	cached, err := cacheGetTokenByKey(token.Key)
	require.NoError(t, err)
	assert.Equal(t, 30, cached.RemainQuota)

	// 变更期间：fence 删除缓存并拦截并发读者手中的过期快照。
	require.NoError(t, invalidateTokenCacheForMutation(token.Key))
	code, err = cacheInitToken(stale)
	require.NoError(t, err)
	assert.Zero(t, code, "the pre-mutation snapshot must not be published while fenced")
	_, err = cacheGetTokenByKey(token.Key)
	assert.Error(t, err)

	// fence 过期后可重新从数据库水合。
	server.FastForward(time.Duration(tokenCacheFenceSeconds+1) * time.Second)
	fresh, err := GetTokenByKey(token.Key, false)
	require.NoError(t, err)
	assert.Equal(t, 100, fresh.RemainQuota)
	cached, err = cacheGetTokenByKey(token.Key)
	require.NoError(t, err)
	assert.Equal(t, 100, cached.RemainQuota)
}
