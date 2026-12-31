package admin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"

	"forest/go-api/internal/huaweidns"
)

type configHuaweiStub struct {
	HuaweiDNSClient
	verify func() error
}

func (s configHuaweiStub) Zones(_ context.Context, q huaweidns.Query) (huaweidns.Page[huaweidns.Zone], error) {
	if q.Current != 1 || q.PageSize != 1 {
		return huaweidns.Page[huaweidns.Zone]{}, errors.New("unexpected probe scope")
	}
	return huaweidns.Page[huaweidns.Zone]{}, s.verify()
}

func huaweiConfigRoot(t *testing.T) *DBService {
	t.Helper()
	useDNSPodConfigRoot(t)
	for _, key := range []string{"HUAWEI_AK", "HUAWEI_SK", "DDNS_TTL", "DNSPOD_SECRET_ID", "DNSPOD_SECRET_KEY", "DNSPOD_AUTH_TYPE", "DNSPOD_EDITION", "DNSPOD_API_TOKEN"} {
		t.Setenv(key, "")
	}
	return &DBService{huaweiDNSClientFactory: func(ak, sk string, ttl int64) HuaweiDNSClient {
		return configHuaweiStub{verify: func() error {
			if ak != "demo-access-1234" || sk != "offline-private" || ttl < 1 {
				return errors.New("unexpected credentials")
			}
			return nil
		}}
	}}
}

func TestHuaweiDNSCredentialsAreSeparateMaskedAndVerified(t *testing.T) {
	s := huaweiConfigRoot(t)
	ctx := t.Context()
	if st, err := s.GetHuaweiDNSConfig(); err != nil || st.Configured || st.TTL != 10 || st.Source != "" {
		t.Fatal(st, err)
	}
	if _, err := s.SaveDNSPodConfig(ctx, DNSPodConfigSaveRequest{SecretID: "pod-only-id", SecretKey: "pod-only-key"}); err != nil {
		t.Fatal(err)
	}
	valid := HuaweiDNSConfigRequest{AK: "demo-access-1234", SK: "offline-private"}
	if err := s.TestHuaweiDNSConfig(ctx, valid); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.GetHuaweiDNSConfig(); st.Configured {
		t.Fatal("test persisted credentials")
	}
	status, err := s.SaveHuaweiDNSConfig(ctx, valid)
	if err != nil || !status.Configured || status.Masked != "****1234" || status.Source != "config" || status.TTL != 10 {
		t.Fatal(status, err)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(adminConfigPath())
		if err != nil || st.Mode().Perm() != 0600 {
			t.Fatal("incorrect local permissions", err)
		}
	}
	general, err := s.FetchConfig(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	exposed, _ := json.Marshal([]any{status, general})
	if strings.Contains(string(exposed), valid.AK) || strings.Contains(string(exposed), valid.SK) {
		t.Fatal("secret in status or general settings")
	}
	if _, err := s.SaveConfig(ctx, map[string]any{huaweiSKKey: "wrong"}); err == nil {
		t.Fatal("general config accepted a Huawei key")
	}
	for _, bad := range []HuaweiDNSConfigRequest{{AK: "wrong"}, {SK: "wrong"}, {AK: "someone", SK: "wrong"}, {AK: "bad\nvalue", SK: "offline-private"}, {AK: "demo-access-1234", Clear: true}} {
		if _, err := s.SaveHuaweiDNSConfig(ctx, bad); err == nil {
			t.Fatal("bad save succeeded")
		}
	}
	if err := s.TestHuaweiDNSConfig(ctx, HuaweiDNSConfigRequest{}); err != nil {
		t.Fatal("failed update replaced saved keys", err)
	}
	ttl := int64(45)
	if st, err := s.SaveHuaweiDNSConfig(ctx, HuaweiDNSConfigRequest{TTL: &ttl}); err != nil || st.TTL != 45 {
		t.Fatal(st, err)
	}
	if st, err := s.SaveHuaweiDNSConfig(ctx, HuaweiDNSConfigRequest{Clear: true}); err != nil || st.Configured || st.TTL != 10 {
		t.Fatal(st, err)
	}
	if _, err := s.HuaweiDNS(); err == nil {
		t.Fatal("cleared account still enabled")
	}
	pod, err := s.dnspodCredentials()
	if err != nil || pod.SecretID != "pod-only-id" || pod.SecretKey != "pod-only-key" {
		t.Fatal("changed DNSPod credentials")
	}
}

func TestHuaweiDNSOverridesDoNotMixOrPersist(t *testing.T) {
	s := huaweiConfigRoot(t)
	ctx := t.Context()
	if _, err := s.SaveHuaweiDNSConfig(ctx, HuaweiDNSConfigRequest{AK: "demo-access-1234", SK: "offline-private"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HUAWEI_AK", "env-user-id")
	if st, err := s.GetHuaweiDNSConfig(); err != nil || st.Configured || st.Problem == "" {
		t.Fatal(st, err)
	}
	if _, err := s.HuaweiDNS(); err == nil {
		t.Fatal("mixed environment and stored credentials")
	}
	t.Setenv("HUAWEI_SK", "env-secret-key")
	t.Setenv("DDNS_TTL", "10")
	if st, err := s.GetHuaweiDNSConfig(); err != nil || !st.Configured || st.Source != "env" || !st.TTLEnv || st.TTL != 10 {
		t.Fatal(st, err)
	}
	for _, ttl := range []string{"0", "-1", "300.5", "oops", "2147483648", "999999999999999999999"} {
		t.Setenv("DDNS_TTL", ttl)
		if _, err := s.HuaweiDNS(); err == nil {
			t.Fatal("invalid env TTL", ttl)
		}
	}
	t.Setenv("DDNS_TTL", "15")
	override := int64(32)
	for _, bad := range []HuaweiDNSConfigRequest{{TTL: &override}, {Clear: true}, {AK: "x", SK: "y"}} {
		if _, err := s.SaveHuaweiDNSConfig(ctx, bad); err == nil {
			t.Fatal("overwrote environment")
		}
	}
	t.Setenv("DDNS_TTL", "")
	if _, err := s.SaveHuaweiDNSConfig(ctx, HuaweiDNSConfigRequest{TTL: &override}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(adminConfigPath())
	if err != nil || strings.Contains(string(raw), "env-user-id") || strings.Contains(string(raw), "env-secret-key") {
		t.Fatal("environment saved to disk")
	}
	t.Setenv("HUAWEI_AK", "")
	t.Setenv("HUAWEI_SK", "")
	if err := s.TestHuaweiDNSConfig(ctx, HuaweiDNSConfigRequest{}); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.GetHuaweiDNSConfig(); st.TTL != 32 || st.Source != "config" {
		t.Fatal(st)
	}
}

func TestHuaweiDNSConcurrentEditDoesNotRevertOtherWriter(t *testing.T) {
	s := huaweiConfigRoot(t)
	s.huaweiDNSClientFactory = func(string, string, int64) HuaweiDNSClient {
		return configHuaweiStub{verify: func() error {
			return updateAdminConfigStore(adminConfigPath(), func(cfg *phpConfigFile) error {
				cfg.values[huaweiTTLKey] = phpConfigValue{kind: phpConfigScalar, scalar: "120"}
				return nil
			})
		}}
	}
	if _, err := s.SaveHuaweiDNSConfig(t.Context(), HuaweiDNSConfigRequest{AK: "demo-access-1234", SK: "offline-private"}); err == nil {
		t.Fatal("lost update")
	}
	if st, err := s.GetHuaweiDNSConfig(); err != nil || st.Configured || st.TTL != 120 {
		t.Fatal(st, err)
	}
}
