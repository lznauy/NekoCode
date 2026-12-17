package main

import (
	"context"
	"errors"
	"flag"
	"log"
	core "nekocode/internal/app"
	utilfs "nekocode/internal/fs"
	modelcatalog "nekocode/provider/catalog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"nekocode/adapter/http"
	"nekocode/runtime/standard"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8765", "HTTP listen address")
	token := flag.String("token", os.Getenv("NEKOCODE_DAEMON_TOKEN"), "optional bearer token for HTTP API")
	cors := flag.String("cors", os.Getenv("NEKOCODE_DAEMON_CORS"), "optional allowed CORS origins for browser dashboards (comma separated, * for any)")
	enableA2A := flag.Bool("a2a", false, "enable the optional A2A Agent Card and protocol endpoints")
	a2aURL := flag.String("a2a-url", "", "public A2A base URL (requires -a2a; default: first local access URL plus /a2a)")
	rolePath := bindRoleFlag(flag.CommandLine)
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatalf("unexpected daemon argument %q", flag.Arg(0))
	}
	if _, err := utilfs.UserHomeDir(); err != nil {
		log.Fatal(err)
	}
	catalogCtx, cancelCatalog := context.WithCancel(context.Background())
	defer cancelCatalog()
	modelcatalog.RefreshInBackground(catalogCtx)

	bot, err := core.NewWithRole(*rolePath)
	if err != nil {
		log.Fatalf("initialize role: %v", err)
	}
	rt, err := standard.WithBot(bot)
	if err != nil {
		log.Fatalf("initialize runtime: %v", err)
	}
	statuses, err := bootstrapConnectors(context.Background(), rt.Connect, os.Getenv)
	if err != nil {
		_ = rt.Close()
		log.Fatalf("initialize connectors: %v", err)
	}
	for _, status := range statuses {
		log.Printf("connector %s: %s", status.name, status.message)
	}

	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		_ = rt.Close()
		log.Fatalf("listen: %v", err)
	}
	host, _, _ := net.SplitHostPort(*addr)
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	boundAddr := net.JoinHostPort(host, port)
	handler, err := newDaemonHandler(rt, boundAddr, httpapi.Options{Token: *token, AllowOrigin: *cors}, *enableA2A, *a2aURL, bot.Role())
	if err != nil {
		_ = rt.Close()
		_ = listener.Close()
		log.Fatalf("initialize HTTP server: %v", err)
	}
	srv := &http.Server{
		Addr:              boundAddr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		printStartup(boundAddr, strings.TrimSpace(*token) != "", strings.TrimSpace(*cors) != "")
		if *enableA2A {
			log.Print("A2A Agent Card: /.well-known/agent-card.json; A2A REST: /a2a")
		}
		if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("daemon failed: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("daemon shutdown error: %v", err)
	}
	if err := rt.Close(); err != nil {
		log.Printf("runtime shutdown error: %v", err)
	}
}

// bindRoleFlag distinguishes an omitted role (standard agent) from a requested
// role with an empty path, which must never start the default agent.
func bindRoleFlag(flags *flag.FlagSet) *string {
	var path string
	flags.Func("role", "NekoCode role ID or manifest path", func(value string) error {
		if strings.TrimSpace(value) == "" {
			return errors.New("role requires a file path")
		}
		if path != "" {
			return errors.New("role specified more than once")
		}
		path = value
		return nil
	})
	return &path
}
