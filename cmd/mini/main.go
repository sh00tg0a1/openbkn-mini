// Command mini runs the OpenBKN core Go services in one process.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	bknapp "github.com/openbkn-ai/bkn-foundry/adp/bkn/bkn-backend/server/app"
	clapp "github.com/openbkn-ai/bkn-foundry/adp/context-loader/agent-retrieval/server/app"
	notifyboot "github.com/openbkn-ai/bkn-foundry/bkn-notify/server/boot"
	safeapp "github.com/openbkn-ai/bkn-foundry/bkn-safe/server/app"
	vegaapp "github.com/openbkn-ai/bkn-foundry/vega/vega-backend/server/app"

	"github.com/sh00tg0a1/openbkn-mini/pkg/fakes"
	"github.com/sh00tg0a1/openbkn-mini/pkg/forward"
	"github.com/sh00tg0a1/openbkn-mini/pkg/gateway"
	"github.com/sh00tg0a1/openbkn-mini/pkg/safe"
)

// Where mini's stand-ins listen: the platform configs under dev/run point here.
// With MINI_SAFE=on the platform's own bkn-safe and Hydra listen at safeAddr,
// hydraAddr and hydraPublicAddr instead of the two stand-ins.
const (
	safeAddr        = "127.0.0.1:3000"
	hydraAddr       = "127.0.0.1:4445"
	hydraPublicAddr = "127.0.0.1:4444"
	modelAddr       = "127.0.0.1:9898"
	nsqAddr         = "127.0.0.1:4151"
	traceAddr       = "127.0.0.1:8081"
	ossAddr         = "127.0.0.1:8095"
)

// Where bkn-notify listens. mini configures it (notifyEnv); the gateway routes
// /api/notify/v1 here and the services publish to BKN_NOTIFY_URL.
const notifyAddr = "127.0.0.1:13024"

// Where the platform services listen, as their configs say.
var (
	vegaAddr = env("MINI_VEGA_ADDR", "127.0.0.1:13014")
	clAddr   = env("MINI_CL_ADDR", "127.0.0.1:30779")
	bknAddr  = env("MINI_BKN_ADDR", "127.0.0.1:13015")
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(healthcheck())
	}

	gwAddr := env("MINI_GATEWAY_ADDR", "127.0.0.1:8000")
	must(checkGatewayPort(gwAddr, insideListeners()), "gateway")

	setDefaults(processDefaults())

	// In the container, MariaDB and OpenSearch run as other compose services.
	if spec := os.Getenv("MINI_FORWARD"); spec != "" {
		must(forward.Start(spec), "forward")
		logf("forwarding %s", spec)
	}

	directModels := loadModels(env("MINI_MODELS_FILE", "./models.json"))
	// bkn-backend embeds concepts with the default embedding model only when
	// told to, and fails writes when told to without one.
	must(setYAMLBool("./config/bkn-backend-config.yaml", "defaultSmallModelEnabled", hasEmbedding(directModels)),
		"bkn-backend model flag")

	// The database server the platform services use, as their configs name it.
	database, err := safe.DatabaseFrom("./config/bkn-backend-config.yaml")
	must(err, "database server")
	setDefaults(notifyEnv(database))

	// The platform's own sign-in and permissions, or their stand-ins.
	realSafe := safeOn()
	publicURL := env("MINI_PUBLIC_URL", "http://127.0.0.1:8000")
	fakeSafeAddr, fakeHydraAddr := safeAddr, hydraAddr
	var hydra *safe.Hydra
	if realSafe {
		fakeSafeAddr, fakeHydraAddr = "", ""
		cfg := safe.Config{
			Database:        database,
			PublicURL:       publicURL,
			SafeAddr:        safeAddr,
			HydraPublicAddr: hydraPublicAddr,
			HydraAdminAddr:  hydraAddr,
			HydraBin:        env("MINI_HYDRA_BIN", "hydra"),
			HydraDir:        env("MINI_HYDRA_DIR", "./hydra-data"),
			Upstreams: safe.Upstreams{
				BKNBackend: bknAddr, VegaBackend: vegaAddr,
			},
		}
		safe.Setenv(cfg)
		must(safe.EnsureDatabase(), "bkn-safe database")
		hydra, err = safe.StartHydra(cfg, func(err error) { fail(fmt.Sprintf("hydra ended: %v", err)) })
		must(err, "hydra")
		must(safe.SeedClients(cfg), "OAuth clients")
		logf("hydra listening on %s (public) and %s (admin)", hydraPublicAddr, hydraAddr)
	}

	must(fakes.Start(fakes.Config{
		SafeAddr:  fakeSafeAddr,
		HydraAddr: fakeHydraAddr,
		ModelAddr: modelAddr,
		NSQAddr:   nsqAddr,
		TraceAddr: traceAddr,
		OSSAddr:   ossAddr,
		OSSDir:    env("MINI_OSS_DIR", "./oss-data"),
		PublicURL: publicURL,
		Models: fakes.ModelUpstream{
			BaseURL:  os.Getenv("MINI_MODEL_UPSTREAM"),
			AppKey:   os.Getenv("MINI_MODEL_UPSTREAM_APPKEY"),
			Insecure: os.Getenv("MINI_MODEL_UPSTREAM_INSECURE") == "1",
		},
		DirectModels: directModels,
		RegistryFile: env("MINI_AUTHZ_REGISTRY", "./authorization-registry.json"),
	}), "start fakes")
	for _, addr := range []string{fakeSafeAddr, fakeHydraAddr, modelAddr, nsqAddr, traceAddr, ossAddr} {
		if addr != "" {
			waitListening("fake", addr, 10*time.Second)
		}
	}

	// Every service is booted before the first one runs: a service installs the
	// licence gate while it boots, and none may once another has started.
	logf("booting services")
	notify, err := notifyboot.Boot(notifyboot.Options{})
	must(err, "bkn-notify boot")
	var safeApp *safeapp.App
	if realSafe {
		safeApp, err = safeapp.Boot(safeapp.Options{})
		must(err, "bkn-safe boot")
	}
	vega, err := vegaapp.Boot(vegaapp.Options{})
	must(err, "vega boot")
	bkn := bknapp.Boot(bknapp.Options{})
	cl, err := clapp.Boot(clapp.Options{})
	must(err, "context-loader boot")

	// bkn-notify first: the others publish to it once they run.
	start("bkn-notify", func() { must(notify.Run(), "bkn-notify run") }, notifyAddr)
	// bkn-safe next: the others ask it for permissions as soon as they run.
	if realSafe {
		start("bkn-safe", func() { must(safeApp.Run(), "bkn-safe run") }, safeAddr)
	}
	// Vega next: bkn-backend calls it during Run and panics if it is down.
	start("vega", func() { must(vega.Run(), "vega run") }, vegaAddr)
	start("context-loader", func() { must(cl.Run(), "context-loader run") }, clAddr)
	start("bkn-backend", bkn.Run, bknAddr)

	gateway.Start(gwAddr, gateway.Routes(realSafe), gateway.Options{Safe: realSafe})
	waitListening("gateway", gwAddr, 10*time.Second)
	if realSafe {
		logf("all services started; open %s and sign in as admin", publicURL)
	} else {
		logf("all services started; open %s", publicURL)
	}

	// Each service also listens for these signals and shuts its own server
	// down; bkn-notify leaves that to its caller. Give them a moment, then end
	// the process.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	logf("shutting down")
	if err := notify.Shutdown(context.Background()); err != nil {
		logf("bkn-notify shutdown: %v", err)
	}
	hydra.Stop()
	time.Sleep(3 * time.Second)
	os.Exit(0)
}

// safeOn reports whether mini runs the platform's own sign-in and permissions
// (bkn-safe and Hydra) instead of the stand-ins that let everyone in as admin.
func safeOn() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MINI_SAFE"))) {
	case "on", "true", "1":
		return true
	}
	return false
}

// healthcheck is the container's health probe: the gateway serves studio.
func healthcheck() int {
	_, port, err := net.SplitHostPort(env("MINI_GATEWAY_ADDR", "127.0.0.1:8000"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	client := http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/studio/")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, resp.Status)
		return 1
	}
	return 0
}

// insideListeners names what else listens inside mini, by address.
func insideListeners() map[string]string {
	inside := map[string]string{
		safeAddr:         "the bkn-safe stand-in",
		hydraAddr:        "the Hydra stand-in",
		modelAddr:        "the model stand-in",
		nsqAddr:          "the NSQ stand-in",
		traceAddr:        "the trace stand-in",
		ossAddr:          "the OSS stand-in",
		vegaAddr:         "vega",
		clAddr:           "context-loader",
		bknAddr:          "bkn-backend",
		notifyAddr:       "bkn-notify",
		"127.0.0.1:6379": "Redis", // started by docker/entrypoint.sh
	}
	if safeOn() {
		inside[safeAddr] = "bkn-safe"
		inside[hydraAddr] = "Hydra (admin)"
		inside[hydraPublicAddr] = "Hydra (public)"
	}
	for _, pair := range strings.Split(os.Getenv("MINI_FORWARD"), ",") {
		if listen, target, ok := strings.Cut(pair, "="); ok {
			inside[strings.TrimSpace(listen)] = "the forward to " + strings.TrimSpace(target)
		}
	}
	return inside
}

// checkGatewayPort refuses a gateway port another part of mini listens on.
// With docker compose the gateway listens on MINI_PORT inside the container as
// well as outside it, so the links mini hands out work in both places.
func checkGatewayPort(gateway string, inside map[string]string) error {
	_, port, err := net.SplitHostPort(gateway)
	if err != nil {
		return err
	}
	for addr, name := range inside {
		if _, p, err := net.SplitHostPort(addr); err == nil && p == port {
			return fmt.Errorf("port %s is taken inside mini by %s; set MINI_PORT to another port", port, name)
		}
	}
	return nil
}

// loadModels reads the models file if there is one. Without it mini runs
// with no models (MINI_MODEL_UPSTREAM can still forward to a platform).
func loadModels(path string) []fakes.DirectModel {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		logf("models: none (no %s)", path)
		return nil
	}
	models, err := fakes.LoadDirectModels(path)
	must(err, "load models")
	logf("models: %d from %s", len(models), path)
	return models
}

func hasEmbedding(models []fakes.DirectModel) bool {
	for _, m := range models {
		if m.Type == "embedding" {
			return true
		}
	}
	return false
}

// setYAMLBool rewrites "key: true|false" in a service config file when it
// differs, since the services read these flags only from their files.
func setYAMLBool(path, key string, value bool) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	re := regexp.MustCompile(`(?m)^(\s*` + regexp.QuoteMeta(key) + `:\s*)(true|false)\s*$`)
	if !re.Match(data) {
		return fmt.Errorf("%s: no %q flag", path, key)
	}
	updated := re.ReplaceAll(data, []byte(fmt.Sprintf("${1}%t", value)))
	if string(updated) == string(data) {
		return nil
	}
	logf("%s: %s = %t", path, key, value)
	return os.WriteFile(path, updated, 0o644)
}

// start runs one service in a goroutine and waits until it is listening.
func start(name string, run func(), addr string) {
	go run()
	waitListening(name, addr, 2*time.Minute)
	logf("%s listening on %s", name, addr)
}

func waitListening(name, addr string, timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		if time.Now().After(deadline) {
			fail(name + ": not listening on " + addr)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// processDefaults are process-wide settings the platform services read from
// the environment.
func processDefaults() map[string]string {
	return map[string]string{
		"BKN_SAFE_URL":                         "http://" + safeAddr,
		"BKN_TRACE_CORE_URL":                   "http://127.0.0.1:8081",
		"BKN_TRACE_ARTIFACT_ENDPOINT":          "http://127.0.0.1:8081/artifacts",
		"BKN_TRACE_EVIDENCE_PUBLISHER_ENABLED": "false",
		// Where vega, Context Loader and bkn-safe publish notifications.
		"BKN_NOTIFY_URL": "http://" + notifyAddr,
		// Studio in mini has no permission-request page, so Context Loader
		// gives no request links and sends no notifications about them.
		"CONTEXT_LOADER_PERMISSION_REQUEST_DISABLED": "true",
		"CONFIG_PROFILE": "./profile",
		"TZ":             "Asia/Shanghai",
	}
}

// setDefaults sets each variable the environment does not set already.
func setDefaults(vars map[string]string) {
	for k, v := range vars {
		if os.Getenv(k) == "" {
			_ = os.Setenv(k, v)
		}
	}
}

// notifyEnv configures bkn-notify as its chart does: tables in the openbkn
// database, which the migration creates, and credentials checked at Hydra's
// admin API and bkn-safe, the stand-ins or the real ones with MINI_SAFE=on.
func notifyEnv(db safe.Database) map[string]string {
	return map[string]string{
		"NOTIFY_HTTP_ADDR":       notifyAddr,
		"NOTIFY_DB_HOST":         db.Host,
		"NOTIFY_DB_PORT":         db.Port,
		"NOTIFY_DB_USER":         db.User,
		"NOTIFY_DB_PASSWORD":     db.Password,
		"NOTIFY_DB_NAME":         "openbkn",
		"NOTIFY_HYDRA_ADMIN_URL": "http://" + hydraAddr,
		"NOTIFY_BKN_SAFE_URL":    "http://" + safeAddr,
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func must(err error, what string) {
	if err != nil {
		fail(fmt.Sprintf("%s: %v", what, err))
	}
}

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[mini] "+format+"\n", args...)
}

func fail(msg string) {
	logf("FATAL %s", msg)
	os.Exit(1)
}
