// Command docker_mysql serves the SQL GunYu demo with a disposable MySQL instance.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/mgtv-tech/sql-gunyu/pkg/mysql"
)

func main() {
	address := flag.String("listen", ":8080", "HTTP listen address")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *address); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

func run(ctx context.Context, address string) error {
	startup, cancelStartup := context.WithTimeout(ctx, time.Minute)
	defer cancelStartup()
	database, err := startMySQL(startup)
	if err != nil {
		return err
	}
	defer database.close()

	dsn, tables, err := database.seed(startup)
	if err != nil {
		return err
	}

	agent, err := mysql.NewAgent(startup, dsn)
	if err != nil {
		return fmt.Errorf("create analysis agent: %w", err)
	}
	defer agent.Close()

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen for demo HTTP requests: %w", err)
	}
	defer listener.Close()
	cancelStartup()

	server := &http.Server{
		Handler:           newDemoHandler(agent.Analyze, tables),
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      12 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	log.Printf("SQL GunYu demo is ready on %s", listener.Addr())

	select {
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return fmt.Errorf("stop demo HTTP server: %w", err)
		}
		return nil
	case <-database.done:
		_ = server.Close()
		return fmt.Errorf("MySQL stopped while the demo was running (status: %v)", database.waitErr)
	case err := <-done:
		return fmt.Errorf("serve demo HTTP requests: %w", err)
	}
}
