package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"papo/internal/models"
)

const channelColumns = "id, name, permissions, type, position, created_at, topic, parent_id"

// Filtros de leitura da busca e da leitura em lote. c é o canal e $1 é
// o usuário. Nem o dono do servidor pode ler uma DM de outros usuários.
const readableServerChannel = `(c.type <> 'dm' AND (
	EXISTS (SELECT 1 FROM servers s WHERE s.owner_id = $1)
	OR c.permissions IS NULL OR c.permissions = '{}'::jsonb
	OR EXISTS (
		SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		WHERE ur.user_id = $1 AND (c.permissions -> r.id::text ->> 'read_channel') = 'true'
	)
))`

const readableChannel = `(` + readableServerChannel + ` OR (c.type = 'dm' AND EXISTS (
	SELECT 1 FROM direct_conversations dc
	WHERE dc.channel_id = c.id AND (dc.user_low_id = $1 OR dc.user_high_id = $1)
	AND NOT EXISTS (
		SELECT 1 FROM user_blocks b
		WHERE (b.user_id = dc.user_low_id AND b.blocked_user_id = dc.user_high_id)
		   OR (b.user_id = dc.user_high_id AND b.blocked_user_id = dc.user_low_id)
	)
)))`

// ErrPositionConflict indica que a posição atual do canal não corresponde
// à posição informada na requisição.
var ErrPositionConflict = errors.New("posição do canal desatualizada")

// ErrInvalidPosition indica que a posição informada está fora do intervalo
// de posições válidas do servidor.
var ErrInvalidPosition = errors.New("posição de canal inválida")

// ErrCategoryNotFound indica que o parent_id informado não é uma categoria
// existente (não existe, não é um UUID ou é um canal que não é category).
var ErrCategoryNotFound = errors.New("categoria não encontrada")

// ErrInitialChannelRoleNotFound indica que uma das roles de access_roles da
// criação do canal não existe. Nesse caso o canal não é criado.
var ErrInitialChannelRoleNotFound = errors.New("role inicial do canal não encontrada")

// initialAccessPermission é o que cada role de access_roles recebe ao criar
// o canal: ler, enviar e entrar em voz. É o mesmo acesso que o cliente
// aplica com PUT /channels/:channel_id/permissions/:role_id ao restringir um
// canal; apagar mensagens continua sendo concedido à parte.
var initialAccessPermission = models.ChannelPermission{
	ReadChannel:  true,
	SendMessages: true,
	ConnectVoice: true,
}

// channelPositionLockKey é a chave do advisory lock que serializa a
// alocação de posições de canais (criação e mudança de posição), evitando
// posições duplicadas em escrita concorrente.
const channelPositionLockKey = "papo:channel-position"

func scanChannel(row rowScanner) (models.Channel, error) {
	var channel models.Channel
	var permissions []byte
	err := row.Scan(
		&channel.ID,
		&channel.Name,
		&permissions,
		&channel.Type,
		&channel.Position,
		&channel.CreatedAt,
		&channel.Topic,
		&channel.ParentID,
	)
	if err != nil {
		return models.Channel{}, err
	}

	channel.Permissions = make(map[string]models.ChannelPermission)
	if len(permissions) > 0 {
		if err := json.Unmarshal(permissions, &channel.Permissions); err != nil {
			return models.Channel{}, fmt.Errorf("falha ao decodificar permissões do canal: %w", err)
		}
	}

	return channel, nil
}

// CreateChannel cria um novo canal com permissões vazias e retorna o registro criado.
// A position é calculada pelo backend: próxima posição (máximo + 1),
// com a alocação serializada por advisory lock para evitar posições duplicadas.
// Topic vazio é gravado como NULL; a validação (máx 512, apenas canais de
// texto) é feita na camada de serviço.
func CreateChannel(ctx context.Context, name, channelType, topic string) (models.Channel, error) {
	return CreateChannelWithOptions(ctx, name, channelType, topic, nil, nil)
}

// CreateChannelWithOptions cria o canal já dentro da categoria parentID (nil:
// sem categoria) e restrito às roles de accessRoles (vazio: canal aberto),
// tudo na mesma transação.
//
// Antes, o cliente criava o canal e depois aplicava categoria e permissões
// em requisições separadas. Como canal sem roles definidas é legível por
// todos, o canal ficava aberto nesse intervalo, e continuava aberto se a
// segunda requisição falhasse. Aqui o canal só existe já restrito.
//
// Retorna ErrCategoryNotFound quando parentID não é uma categoria existente e
// ErrInitialChannelRoleNotFound quando alguma role não existe; nos dois casos
// nada é criado. Roles repetidas contam uma vez.
func CreateChannelWithOptions(ctx context.Context, name, channelType, topic string, parentID *string, accessRoles []string) (models.Channel, error) {
	tx, err := GetDB().BeginTx(ctx, nil)
	if err != nil {
		return models.Channel{}, fmt.Errorf("falha ao criar canal: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		"SELECT pg_advisory_xact_lock(hashtext($1))",
		channelPositionLockKey,
	); err != nil {
		return models.Channel{}, fmt.Errorf("falha ao criar canal: %w", err)
	}

	var parentArg any
	if parentID != nil {
		parent, err := lockCategory(ctx, tx, *parentID)
		if err != nil {
			return models.Channel{}, err
		}
		parentArg = parent
	}

	permissions := make(map[string]models.ChannelPermission, len(accessRoles))
	for _, roleID := range accessRoles {
		// FOR KEY SHARE: a role não pode ser excluída até o commit, senão o
		// canal nasceria apontando para uma role que já não existe.
		// id::text compara sem converter o parâmetro para UUID, então um
		// valor que não é UUID vira "não encontrada" em vez de erro do banco.
		var id string
		err := tx.QueryRowContext(ctx,
			"SELECT id FROM roles WHERE id::text = $1 FOR KEY SHARE",
			roleID,
		).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return models.Channel{}, ErrInitialChannelRoleNotFound
		}
		if err != nil {
			return models.Channel{}, fmt.Errorf("falha ao validar role do canal: %w", err)
		}
		permissions[id] = initialAccessPermission
	}
	permissionJSON, err := json.Marshal(permissions)
	if err != nil {
		return models.Channel{}, fmt.Errorf("falha ao codificar permissões do canal: %w", err)
	}

	// topic vazio vira NULL (canal sem tópico)
	var topicArg any
	if topic != "" {
		topicArg = topic
	}

	row := tx.QueryRowContext(ctx,
		`INSERT INTO channels (name, type, position, topic, parent_id, permissions)
		 VALUES ($1, $2, (SELECT COALESCE(MAX(position), 0) + 1 FROM channels), $3, $4, $5)
		 RETURNING `+channelColumns,
		name, channelType, topicArg, parentArg, string(permissionJSON),
	)

	channel, err := scanChannel(row)
	if err != nil {
		return models.Channel{}, mapStorageError(err)
	}

	if err := tx.Commit(); err != nil {
		return models.Channel{}, fmt.Errorf("falha ao criar canal: %w", err)
	}

	return channel, nil
}

// lockCategory confirma que categoryID é uma categoria existente e a trava
// com FOR KEY SHARE até o fim da transação, para que ela não seja excluída
// antes de o canal passar a apontar para ela. Retorna o id canônico da
// categoria ou ErrCategoryNotFound.
func lockCategory(ctx context.Context, tx *sql.Tx, categoryID string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx,
		"SELECT id FROM channels WHERE id::text = $1 AND type = 'category' FOR KEY SHARE",
		categoryID,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrCategoryNotFound
	}
	if err != nil {
		return "", fmt.Errorf("falha ao validar categoria: %w", err)
	}
	return id, nil
}

// CountChannels conta os canais.
func CountChannels(ctx context.Context) (int, error) {
	var count int
	err := GetDB().QueryRowContext(ctx,
		"SELECT COUNT(*) FROM channels WHERE type <> 'dm'",
	).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("falha ao contar canais: %w", err)
	}

	return count, nil
}

// GetChannelByID busca um canal pelo id.
func GetChannelByID(ctx context.Context, id string) (models.Channel, error) {
	row := GetDB().QueryRowContext(ctx,
		"SELECT "+channelColumns+" FROM channels WHERE id = $1",
		id,
	)

	channel, err := scanChannel(row)
	if err != nil {
		return models.Channel{}, mapStorageError(err)
	}

	return channel, nil
}

// ListChannels lista os canais ordenados por posição (position), com
// created_at e id como desempate.
func ListChannels(ctx context.Context) ([]models.Channel, error) {
	rows, err := GetDB().QueryContext(ctx,
		"SELECT "+channelColumns+" FROM channels WHERE type <> 'dm' ORDER BY position, created_at, id LIMIT 500",
	)
	if err != nil {
		return nil, fmt.Errorf("falha ao listar canais: %w", err)
	}
	defer rows.Close()

	channels := make([]models.Channel, 0)
	for rows.Next() {
		channel, err := scanChannel(rows)
		if err != nil {
			return nil, fmt.Errorf("falha ao ler canal: %w", err)
		}
		channels = append(channels, channel)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("falha ao listar canais: %w", err)
	}

	return channels, nil
}

// UpdateChannel renomeia um canal pelo id e, opcionalmente, atualiza o topic.
// Nome duplicado retorna ErrUniqueViolation.
// Topic nil deixa o tópico atual inalterado; Topic não-nil grava o valor
// (string vazia limpa o tópico, gravando NULL).
func UpdateChannel(ctx context.Context, id, name string, topic *string) (models.Channel, error) {
	var query string
	var args []any
	if topic == nil {
		query = "UPDATE channels SET name = $2 WHERE id = $1 RETURNING " + channelColumns
		args = []any{id, name}
	} else {
		var topicArg any
		if *topic != "" {
			topicArg = *topic
		}
		query = "UPDATE channels SET name = $2, topic = $3 WHERE id = $1 RETURNING " + channelColumns
		args = []any{id, name, topicArg}
	}

	row := GetDB().QueryRowContext(ctx, query, args...)
	channel, err := scanChannel(row)
	if err != nil {
		return models.Channel{}, mapStorageError(err)
	}

	return channel, nil
}

// UpdateChannelPermissions define as permissões de uma role em um canal
// e retorna o canal atualizado.
func UpdateChannelPermissions(ctx context.Context, channelID, roleID string, permission models.ChannelPermission) (models.Channel, error) {
	permissionJSON, err := json.Marshal(permission)
	if err != nil {
		return models.Channel{}, fmt.Errorf("falha ao codificar permissões do canal: %w", err)
	}

	row := GetDB().QueryRowContext(ctx,
		`UPDATE channels
		 SET permissions = COALESCE(permissions, '{}'::jsonb) || jsonb_build_object($2::text, $3::jsonb)
		 WHERE id = $1
		 RETURNING `+channelColumns,
		channelID, roleID, string(permissionJSON),
	)

	channel, err := scanChannel(row)
	if err != nil {
		return models.Channel{}, mapStorageError(err)
	}

	return channel, nil
}

// DeleteChannelRolePermission remove a entrada da role das permissões
// JSONB do canal. Ausência do vínculo é idempotente.
func DeleteChannelRolePermission(ctx context.Context, channelID, roleID string) error {
	result, err := GetDB().ExecContext(ctx,
		`UPDATE channels
		 SET permissions = COALESCE(permissions, '{}'::jsonb) - $2::text
		 WHERE id = $1`,
		channelID, roleID,
	)
	if err != nil { return fmt.Errorf("falha ao remover role das permissões do canal: %w", err) }
	if n, _ := result.RowsAffected(); n == 0 { return ErrNotFound }
	return nil
}

// ChangeChannelPosition move um canal para newPosition e recalcula as
// posições dos demais canais (as posições permanecem contíguas, de 1 até o
// número de canais). A operação é serializada com o mesmo advisory lock da
// criação.
// Retorna ErrNotFound quando o canal não existe, ErrPositionConflict quando
// o canal não está em oldPosition e ErrInvalidPosition quando newPosition
// está fora do intervalo.
func ChangeChannelPosition(ctx context.Context, channelID string, oldPosition, newPosition int) (models.Channel, error) {
	return ChangeChannelPositionWithParent(ctx, channelID, oldPosition, newPosition, nil)
}

// ChangeChannelPositionWithParent move o canal como ChangeChannelPosition e,
// na mesma transação, troca a categoria dele: parentID nil mantém a
// categoria atual, string vazia tira o canal da categoria e um id coloca o
// canal nessa categoria. Mover para outra categoria e reposicionar é uma
// operação só no cliente; em uma transação, o canal nunca fica na posição
// nova com a categoria antiga.
// Retorna ErrCategoryNotFound quando parentID não é uma categoria existente.
// Que só canais de texto e voz têm categoria é validado no serviço (e
// garantido pela constraint channels_parent_only_children).
func ChangeChannelPositionWithParent(ctx context.Context, channelID string, oldPosition, newPosition int, parentID *string) (models.Channel, error) {
	tx, err := GetDB().BeginTx(ctx, nil)
	if err != nil {
		return models.Channel{}, fmt.Errorf("falha ao mudar posição do canal: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		"SELECT pg_advisory_xact_lock(hashtext($1))",
		channelPositionLockKey,
	); err != nil {
		return models.Channel{}, fmt.Errorf("falha ao mudar posição do canal: %w", err)
	}

	var current int
	if err := tx.QueryRowContext(ctx,
		"SELECT position FROM channels WHERE id = $1 FOR UPDATE",
		channelID,
	).Scan(&current); err != nil {
		return models.Channel{}, mapStorageError(err)
	}

	if current != oldPosition {
		return models.Channel{}, ErrPositionConflict
	}

	var newParent any
	if parentID != nil && *parentID != "" {
		parent, err := lockCategory(ctx, tx, *parentID)
		if err != nil {
			return models.Channel{}, err
		}
		newParent = parent
	}

	var count int
	if err := tx.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM channels WHERE type <> 'dm'",
	).Scan(&count); err != nil {
		return models.Channel{}, fmt.Errorf("falha ao mudar posição do canal: %w", err)
	}
	if newPosition < 1 || newPosition > count {
		return models.Channel{}, ErrInvalidPosition
	}

	// Desloca o intervalo de posições entre o ponto atual e o destino para
	// abrir (ou fechar) espaço para o canal movido.
	if newPosition > oldPosition {
		if _, err := tx.ExecContext(ctx,
			"UPDATE channels SET position = position - 1 WHERE type <> 'dm' AND position > $1 AND position <= $2",
			oldPosition, newPosition,
		); err != nil {
			return models.Channel{}, fmt.Errorf("falha ao mudar posição do canal: %w", err)
		}
	} else if newPosition < oldPosition {
		if _, err := tx.ExecContext(ctx,
			"UPDATE channels SET position = position + 1 WHERE type <> 'dm' AND position >= $1 AND position < $2",
			newPosition, oldPosition,
		); err != nil {
			return models.Channel{}, fmt.Errorf("falha ao mudar posição do canal: %w", err)
		}
	}

	// $3 diz se a categoria muda; quando muda, $4 é a nova (NULL tira o
	// canal da categoria).
	row := tx.QueryRowContext(ctx,
		`UPDATE channels
		 SET position = $2,
		     parent_id = CASE WHEN $3::boolean THEN $4::uuid ELSE parent_id END
		 WHERE id = $1
		 RETURNING `+channelColumns,
		channelID, newPosition, parentID != nil, newParent,
	)

	channel, err := scanChannel(row)
	if err != nil {
		return models.Channel{}, mapStorageError(err)
	}

	if err := tx.Commit(); err != nil {
		return models.Channel{}, fmt.Errorf("falha ao mudar posição do canal: %w", err)
	}

	return channel, nil
}

// DeleteChannel exclui um canal pelo id.
func DeleteChannel(ctx context.Context, id string) error {
	result, err := GetDB().ExecContext(ctx,
		"DELETE FROM channels WHERE id = $1",
		id,
	)
	if err != nil {
		return fmt.Errorf("falha ao excluir canal: %w", err)
	}

	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}

	return nil
}

// channelSummaryBaseColumns é a seleção base da visão ChannelSummary: dados
// do canal, última mensagem (LATERAL, pode ser NULL) e o username do autor da
// última mensagem (LEFT JOIN, pode ser NULL).
const channelSummaryBaseColumns = `c.id, c.name, c.permissions, c.type, c.position, c.created_at, c.topic, c.parent_id,
	lm.id, lm.content, lm.author_id, COALESCE(u.username, lm.external_author->>'name'), lm.created_at`

// channelSummaryBaseJoins traz a última mensagem de cada canal (mesma ordem
// de ListMessagesByChannel) e o username do autor.
const channelSummaryBaseJoins = `FROM channels c
	LEFT JOIN LATERAL (
		SELECT m.id, m.content, m.author_id, m.external_author, m.created_at
		FROM messages m
		WHERE m.channel_id = c.id
		ORDER BY m.created_at DESC, m.id DESC
		LIMIT 1
	) lm ON true
	LEFT JOIN users u ON u.id = lm.author_id`

// channelSummaryLastReadColumns/Join trazem o último read do usuário de
// referência em cada canal (user_channel_state; NULL quando o usuário ainda
// não leu o canal).
const channelSummaryLastReadColumns = `, ucs.last_read_message_id, ucs.last_read_at`
const channelSummaryLastReadJoin = `
	LEFT JOIN user_channel_state ucs ON ucs.channel_id = c.id AND ucs.user_id = $1`

// channelSummaryNullLastRead mantém a forma da visão quando o último read não
// se aplica (GetChannelSummary, sem usuário de referência).
const channelSummaryNullLastRead = `, NULL, NULL`

// channelSummaryNotificationColumns/Join trazem a configuração de
// notificação do usuário de referência em cada canal (channel_user_settings;
// NULL quando não há row).
const channelSummaryNotificationColumns = `, cus.notification_settings`
const channelSummaryNotificationJoin = `
	LEFT JOIN channel_user_settings cus ON cus.channel_id = c.id AND cus.user_id = $1`

// channelSummaryNullNotification mantém a forma da visão quando não há
// usuário de referência (GetChannelSummary).
const channelSummaryNullNotification = `, NULL`

// scanChannelSummary lê as colunas de channelSummaryBaseColumns + as colunas
// de último read (channelSummaryLastReadColumns ou channelSummaryNullLastRead)
// + a configuração de notificação (channelSummaryNotificationColumns ou
// channelSummaryNullNotification) e monta o ChannelSummary.
func scanChannelSummary(row rowScanner, roleNames map[string]string) (models.ChannelSummary, error) {
	var summary models.ChannelSummary
	var permissions []byte
	var lastMessageID *string
	var lastMessageContent *string
	var lastMessageAuthorID *string
	var lastMessageUsername *string
	var lastMessageCreatedAt *time.Time
	var lastReadMessageID *string
	var lastReadAt *time.Time
	var notificationSettings *string

	err := row.Scan(
		&summary.ID,
		&summary.Name,
		&permissions,
		&summary.Type,
		&summary.Position,
		&summary.CreatedAt,
		&summary.Topic,
		&summary.ParentID,
		&lastMessageID,
		&lastMessageContent,
		&lastMessageAuthorID,
		&lastMessageUsername,
		&lastMessageCreatedAt,
		&lastReadMessageID,
		&lastReadAt,
		&notificationSettings,
	)
	if err != nil {
		return models.ChannelSummary{}, err
	}

	if notificationSettings != nil {
		summary.NotificationSettings = *notificationSettings
	} else {
		summary.NotificationSettings = models.NotificationTypeOnlyMentions
	}

	if lastMessageID != nil && lastMessageCreatedAt != nil {
		summary.LastMessage = &models.ChannelLastMessage{
			ID:             *lastMessageID,
			Content:        lastMessageContent,
			AuthorID:       lastMessageAuthorID,
			AuthorUsername: lastMessageUsername,
			CreatedAt:      *lastMessageCreatedAt,
		}
	}

	summary.LastReadMessage = lastReadMessageID
	summary.LastReadAt = lastReadAt

	summary.Permissions = make([]models.ChannelPermissionEntry, 0)
	if len(permissions) > 0 {
		raw := make(map[string]models.ChannelPermission)
		if err := json.Unmarshal(permissions, &raw); err != nil {
			return models.ChannelSummary{}, fmt.Errorf("falha ao decodificar permissões do canal: %w", err)
		}

		roleIDs := make([]string, 0, len(raw))
		for roleID := range raw {
			roleIDs = append(roleIDs, roleID)
		}
		sort.Strings(roleIDs)

		for _, roleID := range roleIDs {
			summary.Permissions = append(summary.Permissions, models.ChannelPermissionEntry{
				RoleID:      roleID,
				RoleName:    roleNames[roleID],
				Permissions: raw[roleID],
			})
		}
	}

	return summary, nil
}

// listRoleNames carrega os nomes de todas as roles (id -> name) para
// expandir as permissões dos canais.
func listRoleNames(ctx context.Context) (map[string]string, error) {
	rows, err := GetDB().QueryContext(ctx, "SELECT id, name FROM roles")
	if err != nil {
		return nil, fmt.Errorf("falha ao listar roles: %w", err)
	}
	defer rows.Close()

	names := make(map[string]string)
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("falha ao ler role: %w", err)
		}
		names[id] = name
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("falha ao listar roles: %w", err)
	}

	return names, nil
}

// ListChannelSummaries lista os canais com a visão ChannelSummary, ordenados
// por posição (position), incluindo o último read de userID em cada canal
// (NULL quando o usuário ainda não leu o canal).
func ListChannelSummaries(ctx context.Context, userID string) ([]models.ChannelSummary, error) {
	query := "SELECT " + channelSummaryBaseColumns + channelSummaryLastReadColumns + channelSummaryNotificationColumns + " " +
		channelSummaryBaseJoins + channelSummaryLastReadJoin + channelSummaryNotificationJoin +
		" WHERE c.type <> 'dm' ORDER BY c.position, c.created_at, c.id LIMIT 500"

	rows, err := GetDB().QueryContext(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("falha ao listar canais: %w", err)
	}
	defer rows.Close()

	roleNames, err := listRoleNames(ctx)
	if err != nil {
		return nil, err
	}

	channels := make([]models.ChannelSummary, 0)
	for rows.Next() {
		summary, err := scanChannelSummary(rows, roleNames)
		if err != nil {
			return nil, fmt.Errorf("falha ao ler canal: %w", err)
		}
		channels = append(channels, summary)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("falha ao listar canais: %w", err)
	}

	return channels, nil
}

// GetChannelSummary busca um canal pelo id com a visão ChannelSummary. Não
// tem usuário de referência, então as colunas de último read são NULL.
func GetChannelSummary(ctx context.Context, id string) (models.ChannelSummary, error) {
	row := GetDB().QueryRowContext(ctx,
		"SELECT "+channelSummaryBaseColumns+channelSummaryNullLastRead+channelSummaryNullNotification+" "+channelSummaryBaseJoins+" WHERE c.id = $1",
		id,
	)

	roleNames, err := listRoleNames(ctx)
	if err != nil {
		return models.ChannelSummary{}, err
	}

	summary, err := scanChannelSummary(row, roleNames)
	if err != nil {
		return models.ChannelSummary{}, mapStorageError(err)
	}

	return summary, nil
}
