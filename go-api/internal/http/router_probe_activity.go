package httpapi

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"forest/go-api/internal/admin"
)

type probeActivityRecorder interface {
	RecordProbeReceipt(context.Context, int64, admin.ProbeReceipt) error
	RecordProbeResultTime(context.Context, int64) error
}

func parseProbeReceipt(h http.Header) admin.ProbeReceipt {
	var r admin.ProbeReceipt
	if values := h.Values("X-Forest-DNS-Tasks"); len(values) == 1 {
		if n, err := strconv.ParseUint(values[0], 10, 31); err == nil {
			count := int(n)
			r.DNS = &count
		}
	}
	values := h.Values("X-Forest-Monitor-Tasks")
	if len(values) != 1 || len(values[0]) > 25 {
		return r
	}
	fields := strings.Split(values[0], ",")
	if len(fields) != 4 {
		return r
	}
	var counts [4]int
	total := 0
	for i, v := range fields {
		n, err := strconv.ParseUint(v, 10, 16)
		if err != nil {
			return r
		}
		total += int(n)
		if total > 1000 {
			return r
		}
		counts[i] = int(n)
	}
	r.Monitor = &counts
	return r
}

// Telemetry cannot reject an otherwise successful heartbeat or result batch.
func recordProbeActivity(r *http.Request, s admin.DNSProbeService, id int64, receipt *admin.ProbeReceipt) {
	recorder, ok := s.(probeActivityRecorder)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 150*time.Millisecond)
	defer cancel()
	var err error
	if receipt == nil {
		err = recorder.RecordProbeResultTime(ctx, id)
	} else {
		err = recorder.RecordProbeReceipt(ctx, id, *receipt)
	}
	if err != nil && r.Context().Err() == nil {
		log.Printf("probe #%d activity update unavailable: %v", id, err)
	}
}

func probeActivityByID(ctx context.Context, service admin.DNSManagementService) map[int64]admin.ProbeActivity {
	provider, ok := service.(interface {
		ListProbeActivity(context.Context) (map[int64]admin.ProbeActivity, error)
	})
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	data, err := provider.ListProbeActivity(ctx)
	if err != nil {
		return nil
	}
	return data
}
