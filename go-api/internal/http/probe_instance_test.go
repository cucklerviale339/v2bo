package httpapi

import (
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestProbeInstanceIdentity(t *testing.T) {
	id := probeInstanceID("https://Example.test:443/a/")
	if id == "" || id != probeInstanceID("https://example.test/a") || id == probeInstanceID("https://example.test/A") || id == probeInstanceID("https://example.test:8443/a") || probeInstanceID("") != "" {
		t.Fatal("endpoint identity is unstable")
	}
}

func TestProbeInstancesIndependentLifecycle(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux installer")
	}
	a, b := "https://panel.test:30737", "https://panel.test:30736"
	for _, pair := range [][2]string{{a, b}, {b, a}} {
		t.Run(probeInstanceID(pair[0]), func(t *testing.T) {
			root := t.TempDir()
			write := func(p, data string, mode os.FileMode) {
				t.Helper()
				if e := os.MkdirAll(filepath.Dir(p), 0755); e != nil {
					t.Fatal(e)
				}
				if e := os.WriteFile(p, []byte(data), mode); e != nil {
					t.Fatal(e)
				}
			}
			read := func(p string) string {
				t.Helper()
				v, e := os.ReadFile(p)
				if e != nil {
					t.Fatal(e)
				}
				return string(v)
			}
			// The installer uses only this temporary root, synthetic downloads and a
			// stateful systemctl stub. Never touch a real host unit or network.
			for _, path := range []string{"/etc/systemd/system", "/run/lock", "/bin", "/state"} {
				if e := os.MkdirAll(root+path, 0755); e != nil {
					t.Fatal(e)
				}
			}
			write(root+"/bin/curl", `#!/bin/bash
set -eu
if [[ "$2" == *.sha256 ]]; then
  if [[ -n "${BAD_SHA:-}" ]]; then printf '%064d' 0 >"$4"; else sha256sum "${4%.sha256}" >"$4"; fi
else
  printf '%s' "$2${BUILD:-}" >"$4"
fi
`, 0755)
			write(root+"/bin/systemctl", `#!/bin/bash
set -eu
unit="${!#}"
echo "$*" >> "$ROOT/log"
case "$1" in
 is-active) test -e "$ROOT/state/$unit.active";;
 is-enabled) test -e "$ROOT/state/$unit.enabled";;
 daemon-reload) : ;;
 show) if [[ "$3" == FragmentPath ]];then echo "$ROOT/etc/systemd/system/$unit"
       elif [[ -n "${SHOW_FAILED:-}" ]]; then exit 1
       elif [[ -n "${CUSTOM_DROP_IN:-}" ]]; then echo "$ROOT/override.conf"
       fi ;;
 enable) touch "$ROOT/state/$unit.enabled";;
 restart|start) if [[ "$1" == restart && -n "${FAIL_START:-}" ]];then exit 1;fi; touch "$ROOT/state/$unit.active";;
 stop) rm -f "$ROOT/state/$unit.active";;
 disable) rm -f "$ROOT/state/$unit.enabled";if [[ "$2" == --now ]];then rm -f "$ROOT/state/$unit.active";fi ;;
 *) exit 11 ;;
esac
`, 0755)
			sandbox := strings.NewReplacer("/usr/local/", root+"/usr/local/", "/etc/", root+"/etc/", "/run/lock/", root+"/run/lock/")
			run := func(source string, ok bool, env ...string) {
				t.Helper()
				cmd := exec.Command("bash", "-s")
				cmd.Env = append([]string{"ROOT=" + root, "PATH=" + root + "/bin:/usr/bin:/bin", "TMPDIR=" + root}, env...)
				cmd.Stdin = strings.NewReader(source)
				out, err := cmd.CombinedOutput()
				if (err == nil) != ok {
					t.Fatalf("installer err=%v output=%s", err, out)
				}
			}
			install := func(host, token string, ok bool, env ...string) {
				t.Helper()
				rec := httptest.NewRecorder()
				handleProbeInstall(rec, httptest.NewRequest("GET", "/api/v1/probe/install.sh?api_url="+url.QueryEscape(host)+"&token="+token, nil))
				if rec.Code != 200 {
					t.Fatal(rec.Code)
				}
				body := sandbox.Replace(rec.Body.String())
				if strings.Contains(body, "@@") || strings.Contains(body, "\r") {
					t.Fatal("unexpanded or malformed script")
				}
				run(body, ok, env...)
			}
			config := func(host string) string {
				return root + "/etc/forest-probe/instances/" + probeInstanceID(host) + "/config.json"
			}
			binary := func(host string) string {
				return root + "/usr/local/lib/forest-probe/" + probeInstanceID(host) + "/forest-probe"
			}
			unit := func(host string) string { return "forest-probe-" + probeInstanceID(host) + ".service" }
			active := func(name string) bool { _, err := os.Stat(root + "/state/" + name + ".active"); return err == nil }
			first, second := pair[0], pair[1]
			install(first, "first", true)
			old := read(config(first))
			oldBin := read(binary(first))
			// Re-create the previous stock singleton for the other endpoint.
			legacyConf := root + "/etc/forest-probe/config.json"
			legacyUnit := root + "/etc/systemd/system/forest-probe.service"
			write(legacyConf, `{"api_url":"`+second+`","token":"old","interval":30}`+"\n", 0600)
			write(legacyUnit, strings.NewReplacer("Description=Forest Probe "+probeInstanceID(first), "Description=Forest Probe", binary(first), root+"/usr/local/bin/forest-probe", config(first), legacyConf).Replace(read(root+"/etc/systemd/system/"+unit(first))), 0644)
			write(root+"/state/forest-probe.service.active", "", 0600)
			install(first, "first", true)
			if !active("forest-probe.service") {
				t.Fatal("retired another panel's singleton")
			}
			before := strings.Count(read(root+"/log"), "restart "+unit(first))
			install(second, "second", true)
			if active("forest-probe.service") || !active(unit(first)) || !active(unit(second)) {
				t.Fatal("legacy migration or coexistence failed")
			}
			install(second+"/", "rotated", true, "BUILD=2")
			rotated := read(config(second))
			nextBin := read(binary(second))
			if !strings.Contains(rotated, "rotated") || !strings.HasSuffix(nextBin, "2") {
				t.Fatal("same panel did not update")
			}
			for _, fail := range []string{"BAD_SHA=1", "FAIL_START=1"} {
				install(second, "rejected", false, fail, "BUILD=3")
				if read(config(second)) != rotated || read(binary(second)) != nextBin || !active(unit(second)) {
					t.Fatalf("did not recover after %s", fail)
				}
			}
			if info, err := os.Stat(config(second)); err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("config must be 0600")
			}
			run(read(filepath.Dir(binary(second))+"/uninstall"), true)
			if _, e := os.Stat(config(second)); !os.IsNotExist(e) || active(unit(second)) {
				t.Fatal("uninstall did not retire this instance")
			}
			if read(config(first)) != old || read(binary(first)) != oldBin || !active(unit(first)) || strings.Count(read(root+"/log"), "restart "+unit(first)) != before {
				t.Fatal("sibling changed")
			}
			// Do not assume that a failed systemd inspection means there are no overrides.
			for _, env := range []string{"SHOW_FAILED=1", "CUSTOM_DROP_IN=1"} {
				write(root+"/state/forest-probe.service.active", "", 0600)
				install(second, "new", true, env)
				if !active("forest-probe.service") {
					t.Fatalf("retired custom or unverified unit: %s", env)
				}
			}
			// Even with a matching URL, do not retire customized units.
			write(legacyUnit, read(legacyUnit)+"# custom unit\n", 0644)
			write(root+"/state/forest-probe.service.active", "", 0600)
			install(second, "new", true)
			if !active("forest-probe.service") {
				t.Fatal("changed custom unit")
			}
		})
	}
}
