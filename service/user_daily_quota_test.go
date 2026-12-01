package service

import (
	"context"
	"crypto/hmac"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func TestUserDailyQuotaDatabaseMatrix(t *testing.T) {
	for _, kind := range []common.DatabaseType{common.DatabaseTypeSQLite, common.DatabaseTypeMySQL, common.DatabaseTypePostgreSQL} {
		t.Run(string(kind), func(t *testing.T) {
			var driver gorm.Dialector = sqlite.Open(":memory:")
			if kind != common.DatabaseTypeSQLite {
				dsn := os.Getenv("TEST_" + strings.ToUpper(string(kind)) + "_DSN")
				if dsn == "" {
					t.Skip("isolated database is not configured")
				}
				if kind == common.DatabaseTypeMySQL {
					driver = mysql.Open(dsn)
				} else {
					driver = postgres.Open(dsn)
				}
			}
			db, err := gorm.Open(driver, &gorm.Config{NamingStrategy: schema.NamingStrategy{TablePrefix: "daily_limit_"}})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(4)
			if kind == common.DatabaseTypeSQLite {
				sqlDB.SetMaxOpenConns(1)
			}
			oldDB, oldLogDB, oldNode := model.DB, model.LOG_DB, common.NodeName
			oldMain, oldLog := common.MainDatabaseType(), common.LogDatabaseType()
			oldRedis, oldBatch, oldEnabled := common.RedisEnabled, common.BatchUpdateEnabled, dailyQuotaAccounting.Load()
			model.DB, model.LOG_DB, common.NodeName = db, db, "primary"
			common.RedisEnabled, common.BatchUpdateEnabled = false, false
			common.SetDatabaseTypes(kind, kind)
			t.Setenv("SATELLITE_ROLE", "primary")
			t.Setenv("SATELLITE_SYNC_NODES", `{"daily-us2":"test"}`)
			t.Cleanup(func() {
				model.DB, model.LOG_DB, common.NodeName = oldDB, oldLogDB, oldNode
				common.SetDatabaseTypes(oldMain, oldLog)
				common.RedisEnabled, common.BatchUpdateEnabled = oldRedis, oldBatch
				dailyQuotaAccounting.Store(oldEnabled)
				require.NoError(t, sqlDB.Close())
			})
			tables := []any{&model.DailyQuotaRequest{}, &model.DailyQuotaOutbox{}, &model.UserDailyQuota{}, &model.DailyQuotaHistoryState{}, &model.SatelliteLogReceipt{}, &model.Log{}, &model.SubscriptionPreConsumeRecord{}, &model.UserSubscription{}, &model.SubscriptionPlan{}, &model.Token{}, &model.User{}, &model.SystemTask{}}
			require.NoError(t, db.Migrator().DropTable(tables...))
			// A representative old users/log schema, including existing balances,
			// upgrades additively and remains stable on a second startup.
			require.NoError(t, db.AutoMigrate(&model.User{}, &model.Log{}))
			require.NoError(t, db.Migrator().DropColumn(&model.User{}, "DailyQuotaLimit"))
			require.NoError(t, db.Migrator().DropColumn(&model.User{}, "DailyQuotaRevision"))
			require.NoError(t, db.Migrator().DropColumn(&model.Log{}, "DailyQuotaRecorded"))
			for _, field := range []string{"DailyQuotaOperationID", "DailyQuotaStartedAt", "DailyQuotaAction"} {
				require.NoError(t, db.Migrator().DropColumn(&model.Log{}, field))
			}
			require.NoError(t, db.Model(&model.User{}).Create(map[string]any{"username": "daily-owner", "password": "hash", "aff_code": "daily-owner", "quota": 1000, "used_quota": 7, "auth_version": 1}).Error)
			for range 2 {
				require.NoError(t, db.AutoMigrate(tables...))
			}
			var original model.User
			require.NoError(t, db.First(&original, 1).Error)
			assert.Equal(t, 1000, original.Quota)
			assert.Equal(t, 7, original.UsedQuota)
			assert.Zero(t, original.DailyQuotaLimit)
			query := "select version()"
			if kind == common.DatabaseTypeSQLite {
				query = "select sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(query).Scan(&version).Error)
			t.Logf("database: %s", version)
			now := time.Now().Unix()
			day := model.DailyQuotaDay(now)
			ctx := t.Context()
			op := func(id, action string, revision, amount int64) model.DailyQuotaOperation {
				return model.DailyQuotaOperation{RequestID: id, UserID: 1, StartedAt: now, Revision: revision, Action: action, Amount: amount}
			}
			budget := func() model.UserDailyQuota {
				var value model.UserDailyQuota
				require.NoError(t, db.Where("user_id = ? AND day = ?", 1, day).First(&value).Error)
				return value
			}
			require.NoError(t, db.Model(&model.User{}).Where("id = ?", 1).Update("daily_quota_limit", 100).Error)
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("initializing", "reserve", 1, 150)), "initial history preparation does not block live requests")
			assert.EqualValues(t, 150, budget().Reserved)
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("initializing", "settle", 2, 120)))
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("initializing", "settle", 2, 120)), "initialization settlement remains idempotent")
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("initializing", "reserve", 1, 150)), "a delayed admission cannot restore a settled reservation")
			assert.EqualValues(t, 120, budget().Used)
			assert.Zero(t, budget().Reserved)
			require.NoError(t, model.MarkDailyQuotaHistoryReady(ctx, model.DailyQuotaNodeID(), day))
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("first", "reserve", 1, 70)), "a satellite's unfinished history does not block live requests")
			require.NoError(t, model.MarkDailyQuotaHistoryReady(ctx, "daily-us2", day))
			assert.ErrorIs(t, model.ApplyDailyQuotaOperation(ctx, "daily-us2", op("ready-blocked", "reserve", 1, 1)), model.ErrDailyQuotaExceeded, "ready budgets include charges accepted during initialization")
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("first", "reserve", 1, 70)), "replaying an accepted admission after readiness does not re-evaluate its limit")
			assert.EqualValues(t, 70, budget().Reserved)
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("initializing", "settle", 3, 0)))
			t.Run("readiness failures are not initialization", func(t *testing.T) {
				t.Setenv("SATELLITE_SYNC_NODES", "invalid configuration")
				assert.ErrorIs(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("invalid-readiness", "reserve", 1, 1)), model.ErrDailyQuotaUnavailable)
			})
			assert.ErrorIs(t, model.ApplyDailyQuotaOperation(ctx, "daily-us2", op("second", "reserve", 1, 40)), model.ErrDailyQuotaExceeded)
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("first", "settle", 2, 60)))
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "daily-us2", op("second", "reserve", 1, 40)))
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("first", "reserve", 1, 70)), "late reserve cannot overwrite settlement")
			assert.EqualValues(t, 60, budget().Used)
			assert.EqualValues(t, 40, budget().Reserved)
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "daily-us2", op("second", "release", 2, 0)))
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "daily-us2", op("second", "release", 2, 0)))
			assert.ErrorIs(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("first", "settle", 2, 61)), model.ErrDailyQuotaUnavailable)
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("first", "settle", 3, 120)), "actual in-flight fees are never truncated")
			assert.EqualValues(t, 120, budget().Used)
			assert.ErrorIs(t, model.ApplyDailyQuotaOperation(ctx, "daily-us2", op("blocked", "reserve", 1, 1)), model.ErrDailyQuotaExceeded)
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("first", "settle", 4, 0)))
			previousDay := op("cross-midnight", "reserve", 1, 30)
			previousDay.StartedAt = day - 1
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "daily-us2", previousDay))
			previousDay.Action, previousDay.Revision, previousDay.Amount = "settle", 2, 25
			require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "daily-us2", previousDay))
			assert.Zero(t, budget().Used, "cross-midnight settlement remains on its request day")
			require.NoError(t, db.Model(&model.User{}).Where("id = ?", 1).Update("daily_quota_limit", 60).Error)
			start := make(chan struct{})
			results := make(chan error, 2)
			var workers sync.WaitGroup
			for _, node := range []string{"primary", "daily-us2"} {
				workers.Go(func() {
					<-start
					results <- model.ApplyDailyQuotaOperation(context.Background(), node, op("concurrent", "reserve", 1, 40))
				})
			}
			close(start)
			workers.Wait()
			close(results)
			var accepted, denied int
			for err := range results {
				if err == nil {
					accepted++
				} else {
					require.ErrorIs(t, err, model.ErrDailyQuotaExceeded)
					denied++
				}
			}
			assert.Equal(t, 1, accepted)
			assert.Equal(t, 1, denied)
			assert.EqualValues(t, 40, budget().Reserved)
			for _, node := range []string{"primary", "daily-us2"} {
				require.NoError(t, model.ApplyDailyQuotaOperation(ctx, node, op("concurrent", "release", 2, 0)))
			}
			for _, bad := range []model.DailyQuotaOperation{op("bad", "settle", 1, -1), op("bad", "reserve", 1, common.MaxWalletQuota+1), op("bad", "unknown", 1, 1)} {
				assert.Error(t, model.ApplyDailyQuotaOperation(ctx, "daily-us2", bad))
			}
			assert.Zero(t, budget().Used)
			assert.Zero(t, budget().Reserved)
			require.NoError(t, db.First(&original, 1).Error)
			assert.Equal(t, 1000, original.Quota, "daily budget never charges the wallet itself")

			t.Run("durable revisions and failed projection", func(t *testing.T) {
				first, err := model.StageDailyQuotaOperation(ctx, "durable", 1, now, "observe", 30)
				require.NoError(t, err)
				final, err := model.StageDailyQuotaOperation(ctx, "durable", 1, now, "settle", 20)
				require.NoError(t, err)
				require.NoError(t, model.AcknowledgeDailyQuotaOperation(ctx, first.RequestID, first.Revision))
				pending, err := model.PendingDailyQuotaOperations(ctx, 64)
				require.NoError(t, err)
				require.Len(t, pending, 1)
				assert.Equal(t, final, pending[0])
				require.NoError(t, db.Callback().Update().Before("gorm:update").Register("daily-fail", func(tx *gorm.DB) {
					if tx.Statement.Schema != nil && tx.Statement.Schema.Name == "UserDailyQuota" {
						tx.AddError(errors.New("injected budget write failure"))
					}
				}))
				err = model.ApplyDailyQuotaOperation(ctx, "primary", final)
				require.NoError(t, db.Callback().Update().Remove("daily-fail"))
				require.Error(t, err)
				assert.Zero(t, budget().Used)
				require.NoError(t, deliverDailyQuotaOperations(ctx, pending))
				require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", first))
				assert.EqualValues(t, 20, budget().Used)
				pending, err = model.PendingDailyQuotaOperations(ctx, 64)
				require.NoError(t, err)
				assert.Empty(t, pending)
			})
			t.Run("historical receipts and task refunds", func(t *testing.T) {
				logs := []model.Log{{Id: 101, UserId: 1, CreatedAt: now, Type: model.LogTypeConsume, Quota: 10}, {Id: 102, UserId: 1, CreatedAt: now, Type: model.LogTypeConsume, Quota: 50}, {Id: 103, UserId: 1, CreatedAt: now, Type: model.LogTypeRefund, Quota: 15}, {Id: 104, UserId: 1, CreatedAt: now, Type: model.LogTypeConsume, Quota: 500, DailyQuotaRecorded: true}}
				require.NoError(t, db.Create(&logs).Error)
				require.NoError(t, db.Model(&model.Log{}).Where("id = ?", 101).Update("daily_quota_recorded", nil).Error)
				require.NoError(t, db.Create(&model.SatelliteLogReceipt{SourceNode: "daily-us2", Kind: "log", SourceID: "900", TargetID: 102, PayloadHash: "historical"}).Error)
				done, err := model.PrepareDailyQuotaHistory(ctx)
				require.NoError(t, err)
				assert.True(t, done)
				assert.EqualValues(t, 65, budget().Used)
				require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "daily-us2", op("history:900", "history", 1, 50)), "US2's original is deduplicated against the imported primary row")
				_, err = model.PrepareDailyQuotaHistory(ctx)
				require.NoError(t, err)
				assert.EqualValues(t, 65, budget().Used)
				require.NoError(t, db.Create(&model.Log{Id: 99, UserId: 1, CreatedAt: now, Type: model.LogTypeRefund, Quota: 5}).Error)
				_, err = model.PrepareDailyQuotaHistory(ctx)
				require.NoError(t, err)
				assert.EqualValues(t, 60, budget().Used, "a late commit below a previously observed ID is still retained")
			})
			t.Run("failed funding keeps reservation without inventing a charge", func(t *testing.T) {
				dailyQuotaAccounting.Store(true)
				defer dailyQuotaAccounting.Store(false)
				require.NoError(t, db.Model(&model.User{}).Where("id = ?", 1).Update("daily_quota_limit", 0).Error)
				info := &relaycommon.RelayInfo{UserId: 1, RequestId: "failed-funding", StartTime: time.Unix(now, 0), OriginModelName: "display-model", BillingModelName: "price-alias", IsPlayground: true}
				require.NoError(t, reserveDailyQuota(info, 20, true))
				info.Billing = &BillingSession{relayInfo: info, funding: &WalletFunding{userId: 1}}
				require.NoError(t, db.Callback().Update().Before("gorm:update").Register("daily-funding-fail", func(tx *gorm.DB) {
					if tx.Statement.Schema != nil && tx.Statement.Schema.Name == "User" {
						tx.AddError(errors.New("injected funding failure"))
					}
				}))
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				err := SettleBilling(c, info, 15)
				require.NoError(t, db.Callback().Update().Remove("daily-funding-fail"))
				require.Error(t, err)
				assert.False(t, info.BillingFundingCommitted)
				assert.Zero(t, info.MetricsBilledQuota)
				assert.EqualValues(t, 60, budget().Used)
				assert.EqualValues(t, 20, budget().Reserved)
				releaseDailyQuota(info)
				assert.Zero(t, budget().Reserved)
				info.RequestId = "funded-token-failure"
				info.Billing = nil
				info.IsPlayground = false
				info.DailyQuotaTracked = false
				info.DailyReservedQuota = 0
				require.NoError(t, reserveDailyQuota(info, 20, true))
				require.NoError(t, db.Callback().Update().Before("gorm:update").Register("daily-token-fail", func(tx *gorm.DB) {
					if tx.Statement.Schema != nil && tx.Statement.Schema.Name == "Token" {
						tx.AddError(errors.New("injected token failure"))
					}
				}))
				err = SettleBilling(c, info, 15)
				require.NoError(t, db.Callback().Update().Remove("daily-token-fail"))
				require.Error(t, err)
				assert.True(t, info.BillingFundingCommitted)
				assert.Equal(t, info.RequestId, c.GetString("daily_quota_operation_id"))
				assert.Equal(t, 15, info.MetricsBilledQuota, "committed wallet money is counted even if the token write fails")
				assert.EqualValues(t, 75, budget().Used)
				assert.Zero(t, budget().Reserved)
			})
			t.Run("deleted user cannot poison other users delivery", func(t *testing.T) {
				ghost := model.User{Username: "daily-deleted", AffCode: "daily-deleted"}
				require.NoError(t, db.Create(&ghost).Error)
				_, err := model.StageDailyQuotaOperation(ctx, "a-deleted-terminal", ghost.Id, now, "settle", 10)
				require.NoError(t, err)
				require.NoError(t, db.Unscoped().Delete(&ghost).Error)
				_, err = model.StageDailyQuotaOperation(ctx, "b-existing-terminal", 1, now, "settle", 0)
				require.NoError(t, err)
				require.NoError(t, flushDailyQuotaOperations(ctx))
				pending, err := model.PendingDailyQuotaOperations(ctx, 64)
				require.NoError(t, err)
				assert.Empty(t, pending)
				deletedReserve := op("deleted-admission", "reserve", 1, 1)
				deletedReserve.UserID = ghost.Id
				assert.Error(t, model.ApplyDailyQuotaOperation(ctx, "primary", deletedReserve), "deleted-user acknowledgement cannot admit a new request")
			})
			t.Run("financial logs repair failed terminal writes without double reservation", func(t *testing.T) {
				dailyQuotaAccounting.Store(true)
				defer dailyQuotaAccounting.Store(false)
				previousLogging := common.LogConsumeEnabled
				common.LogConsumeEnabled = false
				defer func() { common.LogConsumeEnabled = previousLogging }()
				for _, actual := range []int{15, 0} {
					owner := model.User{Username: fmt.Sprintf("recovery-%d", actual), AffCode: fmt.Sprintf("recovery-%d", actual), Quota: 1000, DailyQuotaLimit: 30}
					require.NoError(t, db.Create(&owner).Error)
					start := now
					if actual == 0 {
						start = day - 1
					}
					requestDay := model.DailyQuotaDay(start)
					info := &relaycommon.RelayInfo{UserId: owner.Id, RequestId: fmt.Sprintf("recover-final-%d", actual), StartTime: time.Unix(start, 0), IsPlayground: true, OriginModelName: "recovery-model"}
					require.NoError(t, reserveDailyQuota(info, 20, true))
					info.Billing = &BillingSession{relayInfo: info, funding: &WalletFunding{userId: owner.Id}}
					require.NoError(t, db.Callback().Create().Before("gorm:create").Register("daily-terminal-fail", func(tx *gorm.DB) {
						if tx.Statement.Schema != nil && tx.Statement.Schema.Name == "DailyQuotaOutbox" {
							tx.AddError(errors.New("injected terminal persistence failure"))
						}
					}))
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
					require.NoError(t, SettleBilling(c, info, actual), "a budget projection failure does not fabricate a funding failure after money committed")
					require.True(t, info.BillingFundingCommitted)
					assert.False(t, c.GetBool("daily_quota_recorded"))
					model.RecordConsumeLog(c, owner.Id, model.RecordConsumeLogParams{Quota: actual, Other: model.NewLogOther()})
					require.NoError(t, db.Callback().Create().Remove("daily-terminal-fail"))
					var recovery model.Log
					require.NoError(t, db.Where("daily_quota_operation_id = ?", info.RequestId).First(&recovery).Error)
					assert.JSONEq(t, `{"root_info":{"node_name":"primary"}}`, recovery.Other, "disabled logging retains only node metadata, without request contents")
					assert.Equal(t, start, recovery.DailyQuotaStartedAt)
					if actual == 0 {
						require.NoError(t, db.Model(&model.Log{}).Where("id = ?", recovery.Id).Update("created_at", day-1).Error)
					}
					_, err := model.PrepareDailyQuotaHistory(ctx)
					require.NoError(t, err)
					var repaired model.UserDailyQuota
					require.NoError(t, db.Where("user_id = ? AND day = ?", owner.Id, requestDay).First(&repaired).Error)
					assert.EqualValues(t, actual, repaired.Used)
					assert.Zero(t, repaired.Reserved)
					_, err = model.PrepareDailyQuotaHistory(ctx)
					require.NoError(t, err)
					retry := &relaycommon.RelayInfo{UserId: owner.Id, RequestId: info.RequestId + "-next", StartTime: time.Unix(now, 0)}
					require.NoError(t, reserveDailyQuota(retry, 1, true))
					releaseDailyQuota(retry)
					late := model.DailyQuotaOperation{RequestID: info.RequestId, UserID: owner.Id, StartedAt: start, Revision: 1, Action: "observe", Amount: 20}
					require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", late))
					require.NoError(t, db.Where("user_id = ? AND day = ?", owner.Id, requestDay).First(&repaired).Error)
					assert.EqualValues(t, actual, repaired.Used)
					assert.Zero(t, repaired.Reserved)
				}
			})
			t.Run("gift and wallet share the cap", func(t *testing.T) {
				dailyQuotaAccounting.Store(true)
				defer dailyQuotaAccounting.Store(false)
				user, token, _, _ := newFreeAllowanceFixture(t, db)
				require.NoError(t, db.Model(user).Update("daily_quota_limit", 50).Error)
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
				info := &relaycommon.RelayInfo{UserId: user.Id, RequestId: fmt.Sprintf("daily-gift-%d", user.Id), StartTime: time.Unix(now, 0), OriginModelName: "deepseek-flash", TokenId: token.Id, TokenKey: token.Key}
				require.Nil(t, PreConsumeBilling(c, 40, info))
				require.NoError(t, SettleBilling(c, info, 40))
				assert.True(t, c.GetBool("daily_quota_recorded"))
				require.NoError(t, SettleBilling(c, info, 45))
				assert.Equal(t, 40, info.MetricsBilledQuota, "repeated settlement cannot invent a charge that funding never committed")
				var giftBudget model.UserDailyQuota
				require.NoError(t, db.Where("user_id = ? AND day = ?", user.Id, day).First(&giftBudget).Error)
				assert.EqualValues(t, 40, giftBudget.Used)
				other := &relaycommon.RelayInfo{UserId: user.Id, RequestId: fmt.Sprintf("daily-wallet-%d", user.Id), StartTime: time.Unix(now, 0), OriginModelName: "gpt-6", TokenId: token.Id, TokenKey: token.Key}
				denied := PreConsumeBilling(c, 20, other)
				require.NotNil(t, denied)
				assert.Equal(t, http.StatusForbidden, denied.StatusCode)
				require.NoError(t, db.First(user, user.Id).Error)
				assert.Equal(t, 1000, user.Quota, "a failed daily admission neither charges wallet nor bypasses through another funding source")
				task := &model.Task{UserId: user.Id, TaskID: "daily-task", PrivateData: model.TaskPrivateData{Execution: &model.TaskExecutionSnapshot{RequestID: info.RequestId}}}
				recorded, adjustment := recordTaskDailyQuota(task, 25, 40)
				assert.True(t, recorded)
				require.NotNil(t, adjustment)
				require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", *adjustment), "replayed task delta does not refund twice")
				var dayUsage model.UserDailyQuota
				require.NoError(t, db.Where("user_id = ? AND day = ?", user.Id, day).First(&dayUsage).Error)
				assert.EqualValues(t, 25, dayUsage.Used)
				require.NoError(t, db.Callback().Create().Before("gorm:create").Register("daily-task-delta-fail", func(tx *gorm.DB) {
					if tx.Statement.Schema != nil && tx.Statement.Schema.Name == "DailyQuotaOutbox" {
						tx.AddError(errors.New("injected task delta persistence failure"))
					}
				}))
				recorded, failedDelta := recordTaskDailyQuota(task, 20, 25)
				assert.False(t, recorded)
				require.NotNil(t, failedDelta)
				model.RecordTaskBillingLog(model.RecordTaskBillingLogParams{UserId: user.Id, LogType: model.LogTypeRefund, Quota: 5, Other: model.NewLogOther(), DailyQuotaOperation: failedDelta})
				require.NoError(t, db.Callback().Create().Remove("daily-task-delta-fail"))
				_, err := model.PrepareDailyQuotaHistory(ctx)
				require.NoError(t, err)
				recorded, laterDelta := recordTaskDailyQuota(task, 30, 20)
				assert.True(t, recorded)
				require.NotNil(t, laterDelta)
				require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", *failedDelta))
				require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", *laterDelta))
				require.NoError(t, db.Where("user_id = ? AND day = ?", user.Id, day).First(&dayUsage).Error)
				assert.EqualValues(t, 30, dayUsage.Used, "late/replayed negative deltas do not overwrite a later positive adjustment")
			})
			t.Run("satellite admission and durable terminal retry", func(t *testing.T) {
				require.NoError(t, db.Model(&model.User{}).Where("id = ?", 1).Update("daily_quota_limit", 60).Error)
				dailyQuotaAccounting.Store(true)
				defer dailyQuotaAccounting.Store(false)
				t.Setenv("SATELLITE_ROLE", "satellite")
				t.Setenv("SATELLITE_NODE_ID", "daily-us2")
				secret := strings.Repeat("daily-secret-", 4)
				t.Setenv("SATELLITE_SYNC_SECRET", secret)
				var calls atomic.Int64
				var unavailable atomic.Bool
				var tampered atomic.Bool
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if unavailable.Load() {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					body, err := io.ReadAll(r.Body)
					if !assert.NoError(t, err) {
						w.WriteHeader(500)
						return
					}
					node, stamp, nonce := r.Header.Get("X-Satellite-Node"), r.Header.Get("X-Satellite-Time"), r.Header.Get("X-Satellite-Nonce")
					assert.True(t, hmac.Equal([]byte(SatelliteEndpointSignature(secret, "request", SatelliteDailyQuotaPath, node, stamp, nonce, body)), []byte(r.Header.Get("X-Satellite-Signature"))))
					var request SatelliteSyncRequest
					if !assert.NoError(t, common.Unmarshal(body, &request)) {
						w.WriteHeader(400)
						return
					}
					assert.Equal(t, SatelliteDailyQuotaPath, r.URL.Path)
					assert.Equal(t, "daily_quota", request.Mode)
					assert.Empty(t, request.Events)
					assert.Empty(t, request.Accounting)
					assert.Empty(t, request.ConfigDigest)
					assert.Nil(t, request.Instance)
					response := SatelliteSyncResponse{Version: 1}
					for _, op := range request.DailyQuota {
						result := model.DailyQuotaResult{RequestID: op.RequestID, Revision: op.Revision}
						if op.Action == "reserve" && op.RequestID != "remote-accepted" {
							result.Code = "limit_exceeded"
						}
						response.DailyQuota = append(response.DailyQuota, result)
					}
					payload, err := common.Marshal(response)
					if !assert.NoError(t, err) {
						w.WriteHeader(500)
						return
					}
					w.Header().Set("X-Satellite-Signature", SatelliteEndpointSignature(secret, "response", SatelliteDailyQuotaPath, node, stamp, nonce, payload))
					if tampered.Load() {
						payload = []byte(`{"version":1,"config":null}`)
					}
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(payload)
				}))
				defer server.Close()
				t.Setenv("SATELLITE_SYNC_URL", server.URL)
				queued, stageErr := model.StageDailyQuotaOperation(ctx, "unrelated-pending-history", 1, now, "history", 1)
				require.NoError(t, stageErr)
				beforeAdmission := calls.Load()
				info := &relaycommon.RelayInfo{UserId: 1, RequestId: "remote-denied", StartTime: time.Unix(now, 0)}
				assert.ErrorIs(t, reserveDailyQuota(info, 1, true), model.ErrDailyQuotaExceeded)
				assert.Equal(t, beforeAdmission+1, calls.Load(), "admission sends only the current reservation, without flushing unrelated accounting")
				var historical model.DailyQuotaOutbox
				require.NoError(t, db.Where("request_id = ?", queued.RequestID).First(&historical).Error)
				assert.True(t, historical.Pending, "the background worker retains ownership of queued history")
				acceptedInfo := &relaycommon.RelayInfo{UserId: 1, RequestId: "remote-accepted", StartTime: time.Unix(now, 0)}
				require.NoError(t, reserveDailyQuota(acceptedInfo, 1, true), "a permitted request proceeds while unrelated history is still pending")
				assert.Equal(t, beforeAdmission+2, calls.Load())
				require.NoError(t, db.Where("request_id = ?", queued.RequestID).First(&historical).Error)
				assert.True(t, historical.Pending)
				releaseDailyQuota(acceptedInfo)
				releaseDailyQuota(info)
				unavailable.Store(true)
				assert.Error(t, flushDailyQuotaOperations(ctx))
				pending, err := model.PendingDailyQuotaOperations(ctx, 64)
				require.NoError(t, err)
				require.NotEmpty(t, pending)
				unavailable.Store(false)
				require.NoError(t, flushDailyQuotaOperations(ctx))
				pending, err = model.PendingDailyQuotaOperations(ctx, 64)
				require.NoError(t, err)
				assert.Empty(t, pending)
				tampered.Store(true)
				_, err = exchangeDailyQuota(ctx, nil, day)
				assert.ErrorIs(t, err, model.ErrDailyQuotaUnavailable)
				tampered.Store(false)
				require.NoError(t, db.Model(&model.User{}).Where("id = ?", 1).Update("daily_quota_limit", 0).Error)
				before := calls.Load()
				info.RequestId = "remote-unlimited"
				require.NoError(t, reserveDailyQuota(info, 25, true))
				assert.Equal(t, before, calls.Load(), "unlimited requests do not wait for a primary RTT")
				require.NoError(t, recordDailyQuota(info.RequestId, 1, now, "settle", 22))
				require.NoError(t, flushDailyQuotaOperations(ctx))
				pending, err = model.PendingDailyQuotaOperations(ctx, 64)
				require.NoError(t, err)
				assert.Empty(t, pending)
			})
			t.Run("activation barrier and bounded retention", func(t *testing.T) {
				var managed model.User
				require.NoError(t, db.First(&managed, 1).Error)
				managed.DailyQuotaLimit = 200
				require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return managed.EditWithTx(tx, false, &managed.DailyQuotaLimit) }))
				firstVersion := managed.DailyQuotaRevision
				require.Positive(t, firstVersion)
				require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("barrier", "reserve", 1, 1)), "a new configuration revision does not interrupt requests while its history catches up")
				require.NoError(t, model.MarkDailyQuotaHistoryReady(ctx, "primary", day, firstVersion))
				require.NoError(t, model.MarkDailyQuotaHistoryReady(ctx, "daily-us2", day, firstVersion))
				require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("barrier", "reserve", 1, 1)))
				managed.DailyQuotaLimit = 201
				require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return managed.EditWithTx(tx, false, &managed.DailyQuotaLimit) }))
				assert.Greater(t, managed.DailyQuotaRevision, firstVersion, "same-second edits use a serialized revision, not a timestamp")
				require.NoError(t, model.MarkDailyQuotaHistoryReady(ctx, "primary", day, managed.DailyQuotaRevision))
				require.NoError(t, model.MarkDailyQuotaHistoryReady(ctx, "primary", day, firstVersion))
				assert.Error(t, model.MarkDailyQuotaHistoryReady(ctx, "primary", day-86400, managed.DailyQuotaRevision))
				var readiness model.DailyQuotaHistoryState
				require.NoError(t, db.Where("node_id = ?", "primary").First(&readiness).Error)
				assert.Equal(t, managed.DailyQuotaRevision, readiness.ConfigVersion)
				assert.Equal(t, day, readiness.ReadyDay, "a retiring process cannot regress readiness")
				stale := managed
				stale.DailyQuotaLimit = 0
				require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return stale.EditWithTx(tx, false) }))
				assert.Equal(t, 201, stale.DailyQuotaLimit, "unrelated edits preserve the transaction's current cap rather than a stale caller value")
				require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("barrier-next", "reserve", 1, 1)), "the peer can prepare the new revision asynchronously")
				require.NoError(t, model.MarkDailyQuotaHistoryReady(ctx, "daily-us2", day, managed.DailyQuotaRevision))
				assert.ErrorIs(t, model.ApplyDailyQuotaOperation(ctx, "primary", op("updated-ready-limit", "reserve", 1, 201)), model.ErrDailyQuotaExceeded, "the configured limit applies to new requests once the new revision is ready")
				oldDay := day - 31*86400
				oldRows := []model.DailyQuotaOutbox{{RequestID: "cleanup-complete", UserID: 1, StartedAt: oldDay, Revision: 1, Action: "settle", Amount: 3}, {RequestID: "cleanup-pending", UserID: 1, StartedAt: oldDay, Revision: 1, Action: "settle", Pending: true}, {RequestID: "cleanup-task", UserID: 1, StartedAt: oldDay, Revision: 1, Action: "settle", Retain: true}, {RequestID: "cleanup-live", UserID: 1, StartedAt: oldDay, Revision: 1, Action: "reserve"}}
				require.NoError(t, db.Create(&oldRows).Error)
				require.NoError(t, model.CleanupDailyQuotaRecords(ctx))
				var kept []model.DailyQuotaOutbox
				require.NoError(t, db.Where("request_id LIKE ?", "cleanup-%").Order("request_id").Find(&kept).Error)
				require.Len(t, kept, 3)
				for _, row := range kept {
					assert.NotEqual(t, "cleanup-complete", row.RequestID)
				}
				oldRequests := []model.DailyQuotaRequest{{NodeID: "primary", RequestID: "old-done", UserID: 1, Day: oldDay, Revision: 1, Action: "settle"}, {NodeID: "primary", RequestID: "old-task", UserID: 1, Day: oldDay, Revision: 1, Action: "settle", Retain: true}, {NodeID: "primary", RequestID: "old-live", UserID: 1, Day: oldDay, Revision: 1, Action: "reserve", Reserved: 10}}
				require.NoError(t, db.Create(&oldRequests).Error)
				require.NoError(t, model.CleanupDailyQuotaRecords(ctx))
				var count int64
				require.NoError(t, db.Model(&model.DailyQuotaRequest{}).Where("request_id LIKE ?", "old-%").Count(&count).Error)
				assert.EqualValues(t, 2, count)
				replay := op("old-done", "settle", 1, 10)
				replay.StartedAt = oldDay
				require.NoError(t, model.ApplyDailyQuotaOperation(ctx, "primary", replay))
				require.NoError(t, db.Model(&model.DailyQuotaRequest{}).Where("request_id = ?", "old-done").Count(&count).Error)
				assert.Zero(t, count)
			})
			require.NoError(t, db.Migrator().DropTable(tables...))
		})
	}
}
