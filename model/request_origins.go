package model

import (
	"context"
	"slices"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
)

const RequestOriginsSampleLimit = 50000

// RequestOriginRow is deliberately limited to the columns needed for GeoIP;
// request bodies, credentials and billing metadata never enter this query.
type RequestOriginRow struct {
	Id          int
	UserId      int
	Ip          string
	CreatedAt   int64
	RequestId   string
	IngressHost string
}

func GetRequestOriginRows(ctx context.Context, filter LogFilter, userID int, refs []LiveLogRef, includeIngress bool) ([]RequestOriginRow, bool, error) {
	filter.Category = "model"
	filter.Source = LogSourceUsage
	tx := LOG_DB.WithContext(ctx).Model(&Log{})
	var err error
	if userID > 0 {
		filter.Username = ""
		filter.Usernames = nil
		tx, err = filter.forUser(tx, userID)
	} else {
		tx, err = filter.apply(tx)
	}
	if err != nil {
		return nil, false, err
	}
	columns := "logs.id, logs.user_id, logs.ip, logs.created_at, logs.request_id"
	if includeIngress {
		columns += ", " + logIngressHostSQL() + " AS ingress_host"
	}
	tx = tx.Select(columns)
	order := "logs.created_at desc, logs.id desc"
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		order = clickHouseLogOrder("logs.")
	}
	rows := make([]RequestOriginRow, 0)
	if refs == nil {
		if err := tx.Order(order).Limit(RequestOriginsSampleLimit + 1).Find(&rows).Error; err != nil {
			return nil, false, err
		}
		truncated := len(rows) > RequestOriginsSampleLimit
		return rows[:min(len(rows), RequestOriginsSampleLimit)], truncated, nil
	}
	// Journal batches are bounded. Split binds for SQLite and keep ClickHouse
	// reads on its time/request sorting key without selecting log bodies.
	seen := make(map[LiveLogRef]bool, len(refs))
	for batch := range slices.Chunk(refs, 300) {
		ids := make([]int, 0, len(batch))
		times := make([]int64, 0, len(batch))
		requests := make([]string, 0, len(batch))
		for _, ref := range batch {
			if seen[ref] {
				continue
			}
			seen[ref] = true
			ids = append(ids, ref.ID)
			times = append(times, ref.CreatedAt)
			requests = append(requests, ref.RequestID)
		}
		if len(ids) == 0 {
			continue
		}
		query := tx.Session(&gorm.Session{}).Where("logs.id IN ?", ids)
		if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
			query = query.Where("logs.created_at IN ? AND logs.request_id IN ?", times, requests)
		}
		var part []RequestOriginRow
		if err := query.Order(order).Find(&part).Error; err != nil {
			return nil, false, err
		}
		rows = append(rows, part...)
	}
	return rows, false, nil
}

func logIngressHostSQL() string {
	if common.UsingLogDatabase(common.DatabaseTypePostgreSQL) {
		return "new_api_log_ingress_host_v1(logs.other)"
	}
	root := logTransportFact("string", "root_info", "ingress_host")
	admin := logTransportFact("string", "admin_info", "ingress_host")
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		const doc = "ifNull(logs.other, '')"
		root = "if(JSONType(" + doc + ", 'root_info', 'ingress_host') = 'String', " + root + ", '')"
		admin = "if(JSONType(" + doc + ", 'admin_info', 'ingress_host') = 'String', " + admin + ", '')"
	}
	if common.UsingLogDatabase(common.DatabaseTypeSQLite) {
		const doc = "(CASE WHEN json_valid(logs.other) THEN logs.other ELSE '{}' END)"
		root = "CASE WHEN json_type(" + doc + ", '$.root_info.ingress_host') = 'text' THEN json_extract(" + doc + ", '$.root_info.ingress_host') ELSE '' END"
		admin = "CASE WHEN json_type(" + doc + ", '$.admin_info.ingress_host') = 'text' THEN json_extract(" + doc + ", '$.admin_info.ingress_host') ELSE '' END"
	}
	return "COALESCE(NULLIF(" + root + ", ''), " + admin + ")"
}
