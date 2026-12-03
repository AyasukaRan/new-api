package perfmetrics

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"gorm.io/gorm/clause"
)

const DashboardObservationPath = "/internal/dashboard/observations"

// Peers are server-side configuration, never panel-supplied URLs or credentials.
// This uses the home's dedicated metrics bearer credential, not a browser token
// and not the satellite accounting/configuration transport.
type DashboardObservationPeer struct {
	Node          string                         `json:"node"`
	URL           string                         `json:"url"`
	Token         string                         `json:"token"`
	TLSServerName string                         `json:"tls_server_name,omitempty"`
	Business      *model.DashboardBusinessSource `json:"business,omitempty"`
}

func (peer DashboardObservationPeer) validate() error {
	endpoint, err := url.Parse(peer.URL)
	if err != nil || endpoint.Host == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" || (endpoint.Path != "" && endpoint.Path != "/") || peer.Node == "" || len(peer.Node) > 128 || strings.HasPrefix(peer.Node, "@") || len(peer.Token) < 32 || len(peer.Token) > 256 {
		return errors.New("invalid observation peer")
	}
	loopback := net.ParseIP(endpoint.Hostname()).IsLoopback()
	if endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && loopback) {
		return errors.New("observation peers require TLS or a loopback tunnel")
	}
	if peer.TLSServerName != "" {
		if endpoint.Scheme != "https" || len(peer.TLSServerName) > 253 || net.ParseIP(peer.TLSServerName) != nil {
			return errors.New("invalid observation TLS server name")
		}
		for label := range strings.SplitSeq(peer.TLSServerName, ".") {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return errors.New("invalid observation TLS server name")
			}
			for _, char := range label {
				if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '-') {
					return errors.New("invalid observation TLS server name")
				}
			}
		}
	}
	return nil
}

func (peer DashboardObservationPeer) httpClient(timeout time.Duration) (*http.Client, error) {
	client := &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if peer.TLSServerName == "" {
		return client, nil
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("unsupported observation transport")
	}
	transport := base.Clone()
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	// The private tunnel address differs from the peer's certificate and virtual
	// host. Override identity only; keep normal CA and hostname verification.
	transport.TLSClientConfig.ServerName = peer.TLSServerName
	transport.TLSClientConfig.InsecureSkipVerify = false
	client.Transport = transport
	return client, nil
}

func SyncDashboardObservationPeer(ctx context.Context, peer DashboardObservationPeer) (bool, error) {
	if err := peer.validate(); err != nil {
		return false, err
	}
	state, err := model.GetDashboardObservationCheckpoint(ctx, peer.Node)
	if err != nil {
		return false, err
	}
	query := url.Values{"cursor": {strconv.FormatInt(state.Cursor, 10)}, "generation": {state.Generation}}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(peer.URL, "/")+DashboardObservationPath+"?"+query.Encode(), nil)
	if err != nil {
		return false, err
	}
	request.Header.Set("Authorization", "Bearer "+peer.Token)
	client, err := peer.httpClient(5 * time.Second)
	if err != nil {
		return false, err
	}
	if peer.TLSServerName != "" {
		request.Host = peer.TLSServerName
		defer client.CloseIdleConnections()
	}
	response, err := client.Do(request)
	if err != nil {
		return false, errors.New("observation peer is unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false, errors.New("observation peer rejected synchronization")
	}
	const limit = 8 << 20
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(body) > limit {
		return false, errors.New("invalid observation response")
	}
	var batch model.DashboardObservationBatch
	if common.Unmarshal(body, &batch) != nil {
		return false, errors.New("invalid observation response")
	}
	if batch.Generation == state.Generation && batch.Cursor < state.Cursor {
		return false, errors.New("observation cursor moved backwards")
	}
	if err := model.ImportDashboardObservations(ctx, peer.Node, batch); err != nil {
		return false, err
	}
	return batch.More, nil
}

func startDashboardObservationPeers(parent context.Context, workers *sync.WaitGroup) {
	peers, err := dashboardObservationPeers()
	if err != nil {
		common.SysError("dashboard observation peer configuration is invalid")
		return
	}
	for _, peer := range peers {
		workers.Go(func() {
			defer func() {
				if recover() != nil {
					common.SysError("dashboard observation peer stopped unexpectedly")
				}
			}()
			setupCtx, cancel := context.WithTimeout(parent, 2*time.Second)
			model.DB.WithContext(setupCtx).Clauses(clause.OnConflict{DoNothing: true}).Create(&model.DashboardObservationCheckpoint{NodeName: peer.Node})
			cancel()
			for {
				if parent.Err() != nil {
					return
				}
				ctx, cancel := context.WithTimeout(parent, 5*time.Second)
				more, err := SyncDashboardObservationPeer(ctx, peer)
				cancel()
				delay := 5 * time.Second
				if err != nil {
					delay = 10 * time.Second
				} else if more {
					delay = 100 * time.Millisecond
				}
				timer := time.NewTimer(delay)
				select {
				case <-parent.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		})
	}
}

func dashboardObservationPeers() ([]DashboardObservationPeer, error) {
	var peers []DashboardObservationPeer
	raw := os.Getenv("DASHBOARD_METRIC_NODES")
	if raw == "" {
		return peers, nil
	}
	if len(raw) > 16384 || common.UnmarshalJsonStr(raw, &peers) != nil || len(peers) > 16 {
		return nil, model.ErrDashboardInvalid
	}
	seen := map[string]bool{}
	for _, peer := range peers {
		if peer.validate() != nil || seen[peer.Node] || peer.Node == common.NodeName || (peer.Business != nil && peer.Business.Validate() != nil) {
			return nil, model.ErrDashboardInvalid
		}
		seen[peer.Node] = true
	}
	return peers, nil
}
