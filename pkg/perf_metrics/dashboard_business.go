package perfmetrics

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

const DashboardBusinessPath = "/internal/dashboard/business"

func startDashboardBusinessIndex(ctx context.Context, workers *sync.WaitGroup) {
	source, err := DashboardLocalBusinessSource()
	if err != nil || source == nil || source.LogLocalNode == "" || (!common.IsMasterNode && !common.IsSatellite()) {
		return
	}
	workers.Go(func() {
		defer func() {
			if recover() != nil {
				common.SysError("dashboard business index preparation stopped unexpectedly")
			}
		}()
		for ctx.Err() == nil {
			work, cancel := context.WithTimeout(ctx, 5*time.Minute)
			err := model.PrepareDashboardBusinessIndex(work)
			cancel()
			if err == nil {
				return
			}
			if ctx.Err() != nil {
				return
			}
			common.SysError("dashboard business index preparation is pending")
			timer := time.NewTimer(30 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	})
}

type dashboardBusinessOwner struct {
	source model.DashboardBusinessSource
	peer   *DashboardObservationPeer
}

// Local ownership is explicit because historical logs have no reliable node
// column. It is unsafe to guess whether a database contains forwarded copies.
func DashboardLocalBusinessSource() (*model.DashboardBusinessSource, error) {
	raw := os.Getenv("DASHBOARD_BUSINESS_SOURCE")
	if raw == "" {
		return nil, nil
	}
	var source model.DashboardBusinessSource
	if len(raw) > 4096 || common.UnmarshalJsonStr(raw, &source) != nil || source.Validate() != nil {
		return nil, model.ErrDashboardInvalid
	}
	return &source, nil
}

func dashboardBusinessOwners() ([]dashboardBusinessOwner, bool, error) {
	local, err := DashboardLocalBusinessSource()
	if err != nil {
		return nil, true, err
	}
	peers, err := dashboardObservationPeers()
	if err != nil {
		return nil, local != nil || os.Getenv("DASHBOARD_METRIC_NODES") != "", err
	}
	owners := []dashboardBusinessOwner{}
	if local != nil {
		owners = append(owners, dashboardBusinessOwner{source: *local})
	}
	enabled := local != nil || len(peers) > 0
	for i := range peers {
		if peers[i].Business != nil {
			enabled = true
			owners = append(owners, dashboardBusinessOwner{source: *peers[i].Business, peer: &peers[i]})
		}
	}
	if !enabled {
		return nil, false, nil
	}
	if local == nil {
		return nil, true, model.ErrDashboardInvalid
	}
	byID, byNode := map[string]model.DashboardBusinessSource{}, map[string]string{}
	unique := owners[:0]
	for _, owner := range owners {
		if previous, found := byID[owner.source.ID]; found {
			if !slices.Equal(previous.Nodes, owner.source.Nodes) || previous.LogLocalNode != owner.source.LogLocalNode {
				return nil, true, model.ErrDashboardInvalid
			}
			continue // The local authoritative copy wins over an equivalent remote copy.
		}
		for _, node := range owner.source.Nodes {
			if previous := byNode[node]; previous != "" {
				return nil, true, model.ErrDashboardInvalid
			}
			byNode[node] = owner.source.ID
		}
		byID[owner.source.ID] = owner.source
		unique = append(unique, owner)
	}
	// Known remote nodes cannot disappear from totals merely because their
	// ownership was omitted. A shared/forwarded source may cover them instead.
	for _, peer := range peers {
		if byNode[peer.Node] == "" {
			return nil, true, model.ErrDashboardInvalid
		}
	}
	return unique, true, nil
}

// QueryDashboardFederatedData is read-only. It transfers bounded aggregate
// numbers instead of large logs and never acknowledges accounting or settlement.
func QueryDashboardFederatedData(ctx context.Context, query model.DashboardQuery) (*model.DashboardQueryResult, error) {
	if err := model.ValidateDashboardQuery(&query); err != nil {
		return nil, err
	}
	owners, enabled, configurationError := dashboardBusinessOwners()
	if !enabled {
		return model.QueryDashboardData(ctx, query)
	}
	missing := map[string]string{}
	if configurationError != nil {
		for _, target := range query.Queries {
			if model.IsDashboardBusinessMetric(target.Metric) {
				missing[target.RefID] = "business_sources_invalid"
			}
		}
		return model.QueryDashboardDataWithBusiness(ctx, query, model.MergeDashboardBusinessRows(query, nil, missing))
	}
	type sourceResult struct {
		batch  *model.DashboardBusinessBatch
		refs   []string
		reason string
	}
	results := make([]sourceResult, len(owners))
	covered := map[string]bool{}
	for _, owner := range owners {
		for _, node := range owner.source.Nodes {
			covered[node] = true
		}
	}
	for _, target := range query.Queries {
		if !target.Hide && model.IsDashboardBusinessMetric(target.Metric) {
			for _, node := range target.Filters.Nodes {
				if !covered[node] {
					missing[target.RefID] = "business_nodes_unavailable"
				}
			}
		}
	}
	// Two reads at once per already-limited management query; every worker has a
	// deadline and a bounded response. The relay path never invokes this work.
	slots := make(chan struct{}, 2)
	var workers sync.WaitGroup
	for i, owner := range owners {
		selected := query
		selected.Queries = nil
		for _, target := range query.Queries {
			if target.Hide || !model.IsDashboardBusinessMetric(target.Metric) {
				continue
			}
			if len(target.Filters.Nodes) == 0 || slices.ContainsFunc(owner.source.Nodes, func(node string) bool { return slices.Contains(target.Filters.Nodes, node) }) {
				target.Filters.Users = slices.Clone(target.Filters.Users)
				target.Filters.Models = slices.Clone(target.Filters.Models)
				target.Filters.Groups = slices.Clone(target.Filters.Groups)
				target.Filters.Channels = slices.Clone(target.Filters.Channels)
				target.Filters.Nodes = slices.Clone(target.Filters.Nodes)
				selected.Queries = append(selected.Queries, target)
				results[i].refs = append(results[i].refs, target.RefID)
			}
		}
		if len(selected.Queries) == 0 {
			continue
		}
		workers.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				results[i].reason = "business_nodes_unavailable"
				return
			}
			work, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			var batch *model.DashboardBusinessBatch
			var err error
			if owner.peer == nil {
				batch, err = model.QueryDashboardBusiness(work, selected, owner.source)
			} else {
				batch, err = fetchDashboardBusiness(work, *owner.peer, selected)
			}
			if err != nil || model.ValidateDashboardBusinessBatch(batch, selected, owner.source) != nil {
				results[i].reason = "business_nodes_unavailable"
				return
			}
			if batch.QuotaPerUnit != common.QuotaPerUnit {
				results[i].reason = "business_currency_units_mismatch"
				return
			}
			results[i].batch = batch
		})
	}
	workers.Wait()
	batches := []*model.DashboardBusinessBatch{}
	for _, result := range results {
		if result.reason != "" {
			for _, ref := range result.refs {
				missing[ref] = result.reason
			}
		}
		if result.batch != nil {
			batches = append(batches, result.batch)
		}
	}
	return model.QueryDashboardDataWithBusiness(ctx, query, model.MergeDashboardBusinessRows(query, batches, missing))
}

func fetchDashboardBusiness(ctx context.Context, peer DashboardObservationPeer, query model.DashboardQuery) (*model.DashboardBusinessBatch, error) {
	body, err := common.Marshal(query)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(peer.URL, "/")+DashboardBusinessPath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+peer.Token)
	request.Header.Set("Content-Type", "application/json")
	client, err := peer.httpClient(2 * time.Second)
	if err != nil {
		return nil, err
	}
	if peer.TLSServerName != "" {
		request.Host = peer.TLSServerName
		defer client.CloseIdleConnections()
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, model.ErrDashboardInvalid
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, model.ErrDashboardInvalid
	}
	const maximum = 8 << 20
	body, err = io.ReadAll(io.LimitReader(response.Body, maximum+1))
	if err != nil || len(body) > maximum {
		return nil, model.ErrDashboardQueryLimit
	}
	var batch model.DashboardBusinessBatch
	if common.Unmarshal(body, &batch) != nil {
		return nil, model.ErrDashboardInvalid
	}
	return &batch, nil
}

func DashboardBusinessNodes() ([]string, error) {
	owners, enabled, err := dashboardBusinessOwners()
	if err != nil {
		return nil, err
	}
	if !enabled {
		return nil, nil
	}
	var nodes []string
	for _, owner := range owners {
		nodes = append(nodes, owner.source.Nodes...)
	}
	slices.Sort(nodes)
	return nodes, nil
}
