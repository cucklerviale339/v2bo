package httpapi

import (
	"strings"
	"testing"
)

func TestProbeSecretsNeverReachAI(t *testing.T) {
	for _, method := range []string{"GET", "POST"} {
		raw := []byte(`{"data":{"id":9,"name":"QA","secret":"do-not-send-1","install_command":"do-not-send-2","token_plaintext":"do-not-send-3","token_hash":"do-not-send-4","children":[{"secret":"do-not-send-5"}]}}`)
		sanitized, err := sanitizePanelResponse(raw, "application/json")
		if err != nil {
			t.Fatal(err)
		}
		out, err := restorePanelExplicitCredentials("/dns-failover/probes", method, false, raw, sanitized)
		if err != nil || strings.Contains(string(out), "do-not-send") || !strings.Contains(string(out), "QA") {
			t.Fatal(method, err)
		}
	}
}
