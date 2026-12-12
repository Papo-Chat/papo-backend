package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"papo/internal/models"
)

// A posição à direita da comparação é o par (created_at, id) da mensagem
// informada, tanto na leitura individual quanto na leitura em lote.
const advanceReadIfNewer = `ON CONFLICT (user_id, channel_id) DO UPDATE
SET last_read_message_id = EXCLUDED.last_read_message_id,
    last_read_at = EXCLUDED.last_read_at
WHERE COALESCE(
        (SELECT (m.created_at, m.id) FROM messages m WHERE m.id = user_channel_state.last_read_message_id),
        ('epoch'::timestamptz, '00000000-0000-0000-0000-000000000000'::uuid)
    ) < `

// TouchLastReadMessage atualiza o último read do usuário no canal
// (user_channel_state) para a mensagem informada. A atualização só avança
// quando a mensagem informada é mais nova que a última lida (comparação por
// (created_at, id), a mesma ordem da listagem de mensagens); quando a
// mensagem armazenada foi excluída, o valor avança (COALESCE para epoch).
// A linha é criada quando não existe. Sem avanço, retorna nil para que
// uma leitura repetida ou atrasada não gere evento.
func TouchLastReadMessage(ctx context.Context, userID, channelID string, message models.Message) (*models.ReadState, error) {
	var state models.ReadState
	err := GetDB().QueryRowContext(ctx,
		`INSERT INTO user_channel_state (user_id, channel_id, last_read_message_id, last_read_at)
		 VALUES ($1, $2, $3, NOW())
		 `+advanceReadIfNewer+`($4::timestamptz, $3::uuid)
		 RETURNING channel_id, last_read_message_id, last_read_at`,
		userID, channelID, message.ID, message.CreatedAt,
	).Scan(&state.ChannelID, &state.MessageID, &state.LastReadAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("falha ao atualizar o último read do usuário no canal: %w", err)
	}

	state.MessageCreatedAt = message.CreatedAt
	return &state, nil
}

// GetLastReadMessage busca o último read do usuário no canal.
// Retorna ErrNotFound quando não existe.
func GetLastReadMessage(ctx context.Context, userID, channelID string) (models.UserChannelState, error) {
	row := GetDB().QueryRowContext(ctx,
		"SELECT user_id, channel_id, last_read_message_id, last_read_at FROM user_channel_state WHERE user_id = $1 AND channel_id = $2",
		userID, channelID,
	)

	var state models.UserChannelState
	err := row.Scan(
		&state.UserID,
		&state.ChannelID,
		&state.LastReadMessageID,
		&state.LastReadAt,
	)
	if err != nil {
		return models.UserChannelState{}, mapStorageError(err)
	}

	return state, nil
}

// MarkChannelsRead grava o lote inteiro ou nada. As duas listas formam
// pares (canal, mensagem) na ordem do pedido.
func MarkChannelsRead(ctx context.Context, userID string, channels, messages []string) ([]models.ReadState, []models.ReadState, error) {
	tx, err := GetDB().BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()

	// Dois lotes sobrepostos devem bloquear os canais na mesma ordem.
	// Uma mensagem fora do canal ou sem acesso fica fora de targets.
	rows, err := tx.QueryContext(ctx, `
		WITH targets AS (
			SELECT c.id AS channel_id, m.id AS message_id
			FROM unnest($2::uuid[], $3::uuid[]) AS r(channel_id, message_id)
			JOIN channels c ON c.id = r.channel_id
			JOIN messages m ON m.id = r.message_id AND m.channel_id = c.id
			WHERE `+readableChannel+`
			FOR SHARE OF m
		), advanced AS (
			INSERT INTO user_channel_state (user_id, channel_id, last_read_message_id, last_read_at)
			SELECT $1, channel_id, message_id, NOW() FROM targets ORDER BY channel_id
			`+advanceReadIfNewer+`(SELECT (m.created_at, m.id) FROM messages m WHERE m.id = EXCLUDED.last_read_message_id)
			RETURNING channel_id
		)
		SELECT t.channel_id, a.channel_id IS NOT NULL
		FROM targets t LEFT JOIN advanced a USING (channel_id)`, userID, channels, messages)
	if err != nil {
		return nil, nil, fmt.Errorf("falha ao registrar leituras: %w", err)
	}
	defer rows.Close()
	advanced := make(map[string]bool, len(channels))
	for rows.Next() {
		var id string
		var changed bool
		if err := rows.Scan(&id, &changed); err != nil {
			return nil, nil, err
		}
		advanced[id] = changed
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(advanced) != len(channels) {
		return nil, nil, ErrNotFound
	}

	// O upsert mantém as linhas bloqueadas até o commit, inclusive as que
	// já estavam à frente do pedido. Devolvemos a posição efetiva de cada uma.
	rows, err = tx.QueryContext(ctx, `
		SELECT s.channel_id, m.id, m.created_at, s.last_read_at
		FROM unnest($2::uuid[]) WITH ORDINALITY AS r(channel_id, pos)
		JOIN user_channel_state s ON s.channel_id = r.channel_id AND s.user_id = $1
		JOIN messages m ON m.id = s.last_read_message_id
		ORDER BY r.pos`, userID, channels)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	states := make([]models.ReadState, 0, len(channels))
	var changed []models.ReadState
	for rows.Next() {
		var state models.ReadState
		if err := rows.Scan(&state.ChannelID, &state.MessageID, &state.MessageCreatedAt, &state.LastReadAt); err != nil {
			return nil, nil, err
		}
		states = append(states, state)
		if advanced[state.ChannelID] {
			changed = append(changed, state)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(states) != len(channels) {
		return nil, nil, ErrNotFound
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE notifications n SET read = TRUE
		FROM messages m JOIN messages target ON target.channel_id = m.channel_id
		WHERE n.user_id = $1 AND n.message_id = m.id AND NOT n.read
		  AND target.id = ANY($2::uuid[])
		  AND (m.created_at, m.id) <= (target.created_at, target.id)`, userID, messages)
	if err != nil {
		return nil, nil, fmt.Errorf("falha ao marcar notificações do lote: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	return states, changed, nil
}
