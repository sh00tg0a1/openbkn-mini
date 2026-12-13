package main

import (
	"os"
	"strings"
	"testing"

	"github.com/sh00tg0a1/openbkn-mini/pkg/gateway"
	"github.com/sh00tg0a1/openbkn-mini/pkg/safe"
)

func TestCheckGatewayPortRefusesAPortTakenInside(t *testing.T) {
	inside := map[string]string{"127.0.0.1:8080": "bkn-backend", "127.0.0.1:13015": "vega"}
	err := checkGatewayPort("0.0.0.0:8080", inside)
	if err == nil || !strings.Contains(err.Error(), "bkn-backend") {
		t.Fatalf("err = %v, want the service named", err)
	}
	if err := checkGatewayPort("0.0.0.0:8010", inside); err != nil {
		t.Fatalf("free port refused: %v", err)
	}
}

func TestInsideListenersIncludeTheForwards(t *testing.T) {
	t.Setenv("MINI_FORWARD", "127.0.0.1:3306=mariadb:3306, 127.0.0.1:9200=opensearch:9200")
	inside := insideListeners()
	for addr, want := range map[string]string{
		"127.0.0.1:3306":  "the forward to mariadb:3306",
		"127.0.0.1:9200":  "the forward to opensearch:9200",
		"127.0.0.1:13015": "bkn-backend",
	} {
		if inside[addr] != want {
			t.Errorf("%s = %q, want %q", addr, inside[addr], want)
		}
	}
	// The default gateway port is free.
	if err := checkGatewayPort("0.0.0.0:8000", inside); err != nil {
		t.Errorf("default port refused: %v", err)
	}
}

func TestSafeOnReadsTheSwitch(t *testing.T) {
	for value, want := range map[string]bool{"": false, "off": false, "no": false, "on": true, "ON": true, " true ": true, "1": true} {
		t.Setenv("MINI_SAFE", value)
		if got := safeOn(); got != want {
			t.Errorf("MINI_SAFE=%q: safeOn() = %v, want %v", value, got, want)
		}
	}
}

func TestInsideListenersWithSafeNameTheRealServices(t *testing.T) {
	t.Setenv("MINI_SAFE", "on")
	inside := insideListeners()
	for addr, want := range map[string]string{
		"127.0.0.1:3000": "bkn-safe",
		"127.0.0.1:4445": "Hydra (admin)",
		"127.0.0.1:4444": "Hydra (public)",
	} {
		if inside[addr] != want {
			t.Errorf("%s = %q, want %q", addr, inside[addr], want)
		}
	}
	if err := checkGatewayPort("0.0.0.0:4444", inside); err == nil {
		t.Error("gateway allowed on Hydra's public port")
	}
	t.Setenv("MINI_SAFE", "off")
	if _, taken := insideListeners()["127.0.0.1:4444"]; taken {
		t.Error("Hydra's public port reserved although Hydra does not run")
	}
}

func TestProcessDefaultsWireNotificationsAndTurnRequestLinksOff(t *testing.T) {
	defaults := processDefaults()
	if got, want := defaults["BKN_NOTIFY_URL"], "http://"+notifyAddr; got != want {
		t.Errorf("BKN_NOTIFY_URL = %q, want %q", got, want)
	}
	if got := defaults["CONTEXT_LOADER_PERMISSION_REQUEST_DISABLED"]; got != "true" {
		t.Errorf("CONTEXT_LOADER_PERMISSION_REQUEST_DISABLED = %q, want true", got)
	}
	if got, want := defaults["BKN_SAFE_URL"], "http://127.0.0.1:3000"; got != want {
		t.Errorf("BKN_SAFE_URL = %q, want %q", got, want)
	}
}

func TestSetDefaultsKeepsWhatTheEnvironmentSets(t *testing.T) {
	t.Setenv("CONTEXT_LOADER_PERMISSION_REQUEST_DISABLED", "false")
	t.Setenv("MINI_TEST_UNSET", "")
	setDefaults(map[string]string{
		"CONTEXT_LOADER_PERMISSION_REQUEST_DISABLED": "true",
		"MINI_TEST_UNSET": "set",
	})
	if got := os.Getenv("CONTEXT_LOADER_PERMISSION_REQUEST_DISABLED"); got != "false" {
		t.Errorf("explicit setting replaced: %q", got)
	}
	if got := os.Getenv("MINI_TEST_UNSET"); got != "set" {
		t.Errorf("default not applied: %q", got)
	}
}

func TestNotifyEnvUsesThePlatformDatabaseAndMinisIntrospection(t *testing.T) {
	env := notifyEnv(safe.Database{Host: "127.0.0.1", Port: "3306", User: "root", Password: "pw"})
	for key, want := range map[string]string{
		"NOTIFY_HTTP_ADDR":       notifyAddr,
		"NOTIFY_DB_HOST":         "127.0.0.1",
		"NOTIFY_DB_PORT":         "3306",
		"NOTIFY_DB_USER":         "root",
		"NOTIFY_DB_PASSWORD":     "pw",
		"NOTIFY_DB_NAME":         "openbkn",
		"NOTIFY_HYDRA_ADMIN_URL": "http://127.0.0.1:4445",
		"NOTIFY_BKN_SAFE_URL":    "http://127.0.0.1:3000",
	} {
		if env[key] != want {
			t.Errorf("%s = %q, want %q", key, env[key], want)
		}
	}
}

func TestNotifyListensWhereTheGatewaySendsItsUserAPI(t *testing.T) {
	if got := insideListeners()[notifyAddr]; got != "bkn-notify" {
		t.Errorf("listener at %s = %q, want bkn-notify", notifyAddr, got)
	}
	for _, safeMode := range []bool{false, true} {
		found := false
		for _, r := range gateway.Routes(safeMode) {
			if !strings.HasPrefix(r.Prefix, "/api/notify/") {
				continue
			}
			found = true
			if r.Upstream != notifyAddr {
				t.Errorf("safe=%v: %s goes to %s, bkn-notify listens on %s", safeMode, r.Prefix, r.Upstream, notifyAddr)
			}
			if strings.HasPrefix(r.Prefix, "/api/notify/in/") {
				t.Errorf("safe=%v: internal API %s is routed", safeMode, r.Prefix)
			}
		}
		if !found {
			t.Errorf("safe=%v: no route to bkn-notify", safeMode)
		}
	}
}
