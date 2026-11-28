package store

import (
	"context"
	"fmt"

	"papo/push/internal/config"
)

// ReplacePushApps troca a lista de push_apps pelos apps que este papo-push
// entrega, numa transação: o backend só aceita registrar dispositivos desses
// apps, então um app que saiu da configuração deixa de ser aceito.
func (s *Store) ReplacePushApps(ctx context.Context, apps []config.App) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("falha ao iniciar a transação de push_apps: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, "DELETE FROM push_apps"); err != nil {
		return fmt.Errorf("falha ao limpar push_apps: %w", err)
	}
	for _, app := range apps {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO push_apps (provider, app_id) VALUES ($1, $2)",
			app.Provider, app.AppID,
		); err != nil {
			return fmt.Errorf("falha ao gravar o app %s em push_apps: %w", app, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("falha ao gravar push_apps: %w", err)
	}
	return nil
}
