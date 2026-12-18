package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"time"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	addr := flag.String("addr", env("COPILOT_BRIDGE_ADDR", "127.0.0.1:4319"), "listen address")
	cache, _ := os.UserCacheDir()
	data := flag.String("data", env("COPILOT_BRIDGE_DATA", filepath.Join(cache, "opsrelease-copilot-bridge")), "folder for the Copilot runtime's session state")
	runtime := flag.String("runtime", os.Getenv("COPILOT_CLI_PATH"), "path to the Copilot CLI (default: COPILOT_CLI_PATH, or the one embedded at build time)")
	flag.Parse()
	key := os.Getenv("COPILOT_BRIDGE_KEY")

	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		log.Fatalf("copilot-bridge: -addr: %v", err)
	}
	if ip := net.ParseIP(host); (ip == nil || !ip.IsLoopback()) && host != "localhost" && key == "" {
		log.Fatal("copilot-bridge: listening beyond this machine needs COPILOT_BRIDGE_KEY (the server sends it as X-Copilot-Bridge-Key)")
	}
	if err := os.MkdirAll(*data, 0o700); err != nil {
		log.Fatal(err)
	}
	ask := newSDKAsker(*data, *runtime)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := ask.Healthy(ctx); err != nil {
		log.Printf("copilot-bridge: %v (will retry on the next request)", err)
	}
	b := &bridge{ask: ask, key: key, githubAPI: env("GITHUB_API_URL", "https://api.github.com"),
		client: &http.Client{Timeout: 30 * time.Second}, timeout: 3 * time.Minute}
	srv := &http.Server{Addr: *addr, Handler: b.routes(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	log.Printf("copilot-bridge: listening on http://%s", *addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	_ = ask.Stop()
}
