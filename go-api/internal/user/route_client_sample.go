package user

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	ClientSampleSubscription = "subscription"
	ClientSampleApp          = "app"
	ClientSampleProvider     = "provider"
	ClientSampleNodes        = "nodes"
)

type routeClientHint struct {
	ua             *string
	created, epoch int64
}

type clientDeliveryKey struct{}
type clientDelivery struct {
	hint                     *routeClientHint
	channel                  string
	deliveredAt, completedNS int64
}

// A truncated substring could turn a denied UA branch into a match. Keep an
// unknown marker for unsafe or oversized values instead. Never copy a URL,
// credentials, request headers or a client address into the sample.
func routeSampleUA(value string) *string {
	value = strings.TrimSpace(value)
	if len(value) > 512 || !utf8.ValidString(value) || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return nil
	}
	lower := strings.ToLower(value)
	for _, marker := range []string{"://", "token=", "auth_data=", "password=", "authorization:", "bearer "} {
		if strings.Contains(lower, marker) {
			return nil
		}
	}
	return &value
}

// WithDeliveredRouteClient binds the finite channel name to this request's
// resolved identity and actual decision UA. The caller must have completed a
// successful body write. A sample is inserted only if that body also yields
// a recorded endpoint. Other callers of RecordRouteDelivery cannot update it.
func WithDeliveredRouteClient(ctx context.Context, channel string) context.Context {
	switch channel {
	case ClientSampleSubscription, ClientSampleApp, ClientSampleProvider, ClientSampleNodes:
	default:
		return ctx
	}
	t, _ := ctx.Value(addressTraceKey{}).(*addressTrace)
	if t == nil || t.client == nil || len(t.routes) == 0 {
		return ctx
	}
	return context.WithValue(ctx, clientDeliveryKey{}, clientDelivery{hint: t.client, channel: channel, deliveredAt: routeTime(), completedNS: time.Now().UnixNano()})
}
