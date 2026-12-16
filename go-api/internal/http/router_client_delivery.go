package httpapi

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	usersvc "forest/go-api/internal/user"
)

type routeDeliveryRecorder interface {
	RecordRouteDelivery(context.Context, int64, []usersvc.RouteReceipt) error
	MarkRouteDeliveryFailure(context.Context) error
}

// Route identities stay on the request. A rendered node may disappear when
// converting to another format, so only inspect successfully written bodies.
func trackRouteDelivery(w http.ResponseWriter, r *http.Request, service usersvc.Service, userID int64, servers []map[string]any) (http.ResponseWriter, func()) {
	recorder, ok := service.(routeDeliveryRecorder)
	if !ok || len(servers) == 0 {
		return w, func() {}
	}
	candidates := make([]usersvc.RouteDecision, 0, len(servers))
	missing := false
	for _, server := range servers {
		entry, found := usersvc.RouteTraceOf(r.Context(), server)
		if !found || entry.User != userID {
			missing = true
			continue
		}
		candidates = append(candidates, entry)
	}
	channel := usersvc.ClientSampleSubscription
	switch r.URL.Path {
	case "/api/v1/user/server/fetch":
		channel = usersvc.ClientSampleNodes
	case "/api/v1/client/forest/entry-provider":
		channel = usersvc.ClientSampleProvider
	case "/api/v1/client/app/getConfig":
		channel = usersvc.ClientSampleApp
	}
	return watchRouteDelivery(w, r.Context(), recorder, userID, candidates, missing, channel)
}

func watchRouteDelivery(w http.ResponseWriter, ctx context.Context, recorder routeDeliveryRecorder, userID int64, candidates []usersvc.RouteDecision, missing bool, channel string) (http.ResponseWriter, func()) {
	writer := &dispatchDeliveryWriter{ResponseWriter: w}
	return writer, func() {
		if recovered := recover(); recovered != nil {
			panic(recovered)
		}
		if writer.status != http.StatusOK {
			return
		}
		fail := func() {
			audit, cancel := context.WithTimeout(context.WithoutCancel(ctx), 500*time.Millisecond)
			defer cancel()
			if err := recorder.MarkRouteDeliveryFailure(audit); err != nil {
				log.Print("无法记录订阅回执缺口")
			}
		}
		if writer.failed || missing {
			fail()
			return
		}
		if raw := strings.TrimSpace(writer.Header().Get("Content-Length")); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n != int64(writer.body.Len()) {
				fail()
				return
			}
		}
		if writer.body.Len() == 0 {
			return
		}
		ctx = usersvc.WithDeliveredRouteClient(ctx, channel)
		var entries []usersvc.RouteReceipt
		if channel == usersvc.ClientSampleNodes {
			var ok bool
			entries, ok = matchServerListReceipts(ctx, userID, writer.body.Bytes())
			if !ok {
				fail()
				return
			}
		} else {
			_, actual := parseDeliveredEndpoints(writer.body.Bytes(), true)
			entries = matchRouteReceipts(candidates, actual)
		}
		if len(entries) == 0 {
			return
		}
		audit, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if err := recorder.RecordRouteDelivery(audit, userID, entries); err != nil {
			fail()
		}
	}
}

// The server-list API preserves type and ID. Keep two distinct nodes even
// when their names and endpoints coincide. Port and host still have to
// match this request's trace. Other client formats omit the node ID.
func matchServerListReceipts(ctx context.Context, userID int64, body []byte) ([]usersvc.RouteReceipt, bool) {
	var response struct {
		Data []struct {
			Type, Host string
			ID         json.Number
			Port       any
		}
	}
	if err := json.Unmarshal(body, &response); err != nil || response.Data == nil {
		return nil, false
	}
	out := make([]usersvc.RouteReceipt, 0, len(response.Data))
	seen := make(map[string]bool, len(response.Data))
	for _, node := range response.Data {
		r, ok := usersvc.RouteTraceOf(ctx, map[string]any{"id": node.ID.String(), "type": node.Type, "host": node.Host, "port": node.Port})
		if !ok || r.User != userID || r.Unknown || r.Node == "" {
			return nil, false
		}
		if seen[r.Node] {
			continue
		}
		seen[r.Node] = true
		out = append(out, r.Receipt(true))
	}
	return out, true
}

func isSubscriptionInfoName(name string) bool {
	return strings.HasPrefix(name, "剩余流量：") || strings.HasPrefix(name, "套餐到期：") || strings.HasPrefix(name, "距离下次重置剩余：")
}

// A shared endpoint without a unique rendered name proves exposure only.
// Count each node at most once, even if a profile repeats it in several lists.
func matchRouteReceipts(candidates []usersvc.RouteDecision, actual map[deliveryAddress]map[string]bool) []usersvc.RouteReceipt {
	byEndpoint := map[deliveryAddress][]usersvc.RouteDecision{}
	var order []deliveryAddress
	for _, entry := range candidates {
		if entry.Unknown || entry.Node == "" || entry.Port <= 0 || entry.Port > 65535 {
			continue
		}
		addr := deliveryAddress{usersvc.NormalizeDispatchHost(entry.Host), strconv.FormatInt(entry.Port, 10)}
		if len(actual[addr]) == 0 {
			continue
		}
		if len(byEndpoint[addr]) == 0 {
			order = append(order, addr)
		}
		byEndpoint[addr] = append(byEndpoint[addr], entry)
	}
	var out []usersvc.RouteReceipt
	for _, addr := range order {
		items := byEndpoint[addr]
		names := map[string]int{}
		for _, e := range items {
			names[strings.TrimSpace(e.Name)]++
		}
		visible, named := false, false
		for name := range actual[addr] {
			if isSubscriptionInfoName(name) {
				continue
			}
			visible = true
			if name != "" && name != "<nil>" {
				named = true
			}
		}
		if !visible {
			continue
		}
		start := len(out)
		for _, e := range items {
			name := strings.TrimSpace(e.Name)
			if (len(items) == 1 && !named) || (name != "" && name != "<nil>" && !isSubscriptionInfoName(name) && actual[addr][name] && names[name] == 1) {
				out = append(out, e.Receipt(true))
			}
		}
		if len(out) == start {
			out = append(out, items[0].Receipt(false))
		}
	}
	return out
}
