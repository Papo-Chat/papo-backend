// Command papo-push é o worker de entrega de push do Papo. Ele consome a
// push_outbox (PostgreSQL), resolve os dispositivos do usuário e envia o push
// pela credencial do app de cada dispositivo: FCM direto (um service account
// por projeto Firebase em PUSH_FCM_CREDENTIALS) ou relay remoto
// (PUSH_FCM_RELAYS + PUSH_FCM_RELAY_TOKENS). É o único processo responsável
// pela entrega push; o papo-backend só grava jobs na outbox e supervisiona
// este processo.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"papo/push/internal/config"
	"papo/push/internal/delivery"
	"papo/push/internal/health"
	"papo/push/internal/store"
	"papo/push/internal/worker"
)

func main() {
	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		slog.Error("falha ao carregar a configuração do papo-push", "err", err)
		os.Exit(1)
	}
	if len(cfg.LegacyProviders) > 0 {
		slog.Warn("PUSH_PROVIDERS está obsoleta: liste os arquivos de service account em PUSH_FCM_CREDENTIALS",
			"providers", cfg.LegacyProviders)
	}

	// Conexão com o PostgreSQL (mesmo banco do backend).
	db, err := store.New(cfg)
	if err != nil {
		slog.Error("falha ao conectar ao PostgreSQL", "err", err)
		os.Exit(1)
	}
	defer func() {
		if err := db.Close(); err != nil {
			slog.Error("falha ao fechar a conexão com o PostgreSQL", "err", err)
		}
	}()

	// Delivery: um por app (provider + app_id), com o app_id do FCM direto
	// lido do próprio service account.
	apps, err := cfg.ResolveApps(config.ServiceAccountProjectID)
	if err != nil {
		slog.Error("falha ao ler os apps de push", "err", err)
		os.Exit(1)
	}
	deliverers, err := buildDeliverers(cfg, apps)
	if err != nil {
		slog.Error("falha ao inicializar a entrega push", "err", err)
		os.Exit(1)
	}

	// Publica os apps atendidos: o backend só aceita registrar dispositivos deles.
	if err := publishApps(db, apps); err != nil {
		slog.Error("falha ao publicar os apps de push", "err", err)
		os.Exit(1)
	}

	// Health endpoint (127.0.0.1:PUSH_HEALTH_PORT) — usado pelo supervisor.
	healthServer := health.New(cfg, db.Ping, config.FCMProvider)
	go func() {
		slog.Info("healthz ouvindo em 127.0.0.1", "port", cfg.PushHealthPort)
		if err := healthServer.Start(); err != nil {
			slog.Error("falha no endpoint de health", "err", err)
		}
	}()

	// Worker: consome a outbox até o shutdown.
	w := worker.New(cfg, db, deliverers)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	slog.Info("papo-push iniciado",
		"workers", cfg.PushWorkers,
		"batch_size", cfg.PushBatchSize,
		"max_attempts", cfg.PushMaxAttempts,
		"apps", len(apps),
	)
	if err := w.Run(ctx); err != nil {
		slog.Error("falha no worker de push", "err", err)
	}
	slog.Info("papo-push encerrado")
}

// buildDeliverers cria a entrega de cada app configurado.
func buildDeliverers(cfg *config.Config, apps []config.AppConfig) (map[config.App]delivery.Delivery, error) {
	deliverers := make(map[config.App]delivery.Delivery, len(apps))
	for _, a := range apps {
		var d delivery.Delivery
		var err error
		if a.IsRelay() {
			d, err = delivery.NewRelay(a.RelayURL, a.RelayToken, cfg.PushRequestTimeout)
		} else {
			d, err = delivery.NewFCM(a.Credentials)
		}
		if err != nil {
			return nil, fmt.Errorf("app %s: %w", a.App, err)
		}
		deliverers[a.App] = d
		slog.Info("app de push configurado", "app", a.App.String(), "relay", a.IsRelay())
	}
	return deliverers, nil
}

// publishApps grava em push_apps os apps que este papo-push entrega.
func publishApps(db *store.Store, apps []config.AppConfig) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	list := make([]config.App, 0, len(apps))
	for _, a := range apps {
		list = append(list, a.App)
	}
	return db.ReplacePushApps(ctx, list)
}
