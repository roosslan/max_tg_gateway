package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func run(ctx context.Context) error {
	configPath := flag.String("config", defaultConfigPath(), "Путь к ini.toml")
	check := flag.Bool("check", false, "Проверить конфигурацию без сетевых запросов")
	flag.Parse()
	cfg, e := loadConfig(*configPath)
	if e != nil {
		return e
	}
	if *check {
		fmt.Println("Конфигурация корректна")
		return nil
	}
	store, e := openStore(filepath.Join(filepath.Dir(*configPath), "state.json"))
	if e != nil {
		return e
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	g := &Gateway{cfg: cfg, store: store, client: &http.Client{Timeout: 65 * time.Second}, tgBase: "https://api.telegram.org", fileBase: "https://api.telegram.org", maxBase: "https://platform-api2.max.ru"}
	defer g.client.CloseIdleConnections()
	sources := []string{"max"}
	if cfg.enabled() {
		sources = append(sources, "tg")
	}
	results := make(chan error, len(sources))
	for _, source := range sources {
		go func(s string) { results <- g.poll(ctx, s) }(source)
	}
	e = <-results
	cancel()
	for i := 1; i < len(sources); i++ {
		<-results
	}
	if ctx.Err() != nil && e == context.Canceled {
		return nil
	}
	return e
}
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if e := run(ctx); e != nil {
		log.Printf("Ошибка шлюза: %v", e)
		os.Exit(1)
	}
}
