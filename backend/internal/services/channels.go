package services

import (
	"context"
	"errors"
	"sort"
	"unicode/utf8"

	"papo/internal/models"
	"papo/internal/storage"
	"papo/internal/webrtc"
)

// ErrChannelNotFound indica que o canal não existe.
var ErrChannelNotFound = errors.New("canal não encontrado")

// ErrChannelNameTaken indica que o nome do canal já está em uso.
var ErrChannelNameTaken = errors.New("nome do canal já existe")

// ErrRoleNotFound indica que a role não existe.
var ErrRoleNotFound = errors.New("role não encontrada")

// ErrCategoryNotFound indica que o parent_id informado não é uma categoria
// existente.
var ErrCategoryNotFound = errors.New("categoria não encontrada")

// ErrNestedCategory indica que uma categoria recebeu parent_id: categorias
// não ficam dentro de outra categoria. É um erro à parte de ErrInvalidInput
// para não mudar a mensagem que os clientes já recebem nos outros casos.
var ErrNestedCategory = errors.New("categoria não pode ficar dentro de outra categoria")

// ErrChannelLimitReached indica que o limite de canais foi atingido.
var ErrChannelLimitReached = errors.New("limite de canais atingido")

// ErrChannelPositionConflict indica que a posição atual do canal não
// corresponde à old_position informada (a ordem mudou após a leitura).
var ErrChannelPositionConflict = errors.New("posição do canal desatualizada")

// maxChannelNameLength é o tamanho máximo do nome de um canal (32 caracteres, README).
const maxChannelNameLength = 32

// maxChannelTopicLength é o tamanho máximo do tópico de um canal
// (512 caracteres, README).
const maxChannelTopicLength = 512

// maxChannels é o número máximo de canais (500, README).
const maxChannels = 500

// ListChannels lista os canais com permissões expandidas, a última mensagem
// de cada um e o último read de userID em cada canal (README).
func ListChannels(ctx context.Context, userID string) ([]models.ChannelSummary, error) {
	return storage.ListChannelSummaries(ctx, userID)
}

// CreateChannel cria um novo canal
// (README: o body de criação tem name, type e topic; type é opcional e padrão
// "text", aceita "text", "category" ou "voice"; topic é opcional, máx 512
// caracteres e válido apenas para canais de texto/voz).
// Retorna ErrInvalidInput quando o nome está vazio ou acima de 32
// caracteres, quando o type é inválido, quando o topic excede 512 caracteres
// ou quando um canal category recebe topic, ErrChannelLimitReached quando o
// limite de 500 canais já foi atingido e ErrChannelNameTaken quando o nome
// já está em uso.
func CreateChannel(ctx context.Context, actorID, name, channelType, topic string) (models.ChannelSummary, error) {
	return CreateChannelWithOptions(ctx, actorID, name, channelType, topic, nil, nil)
}

// CreateChannelWithOptions cria o canal como CreateChannel e, na mesma
// transação, o coloca na categoria parentID e o restringe às roles de
// accessRoles (README: campos opcionais parent_id e access_roles de
// POST /channels). Sem esses campos o comportamento é o de sempre: canal sem
// categoria e aberto. parent_id vazio também significa sem categoria.
// Além dos erros de CreateChannel, retorna ErrNestedCategory quando uma
// categoria recebe parent_id, ErrCategoryNotFound
// quando parent_id não é uma categoria existente e ErrRoleNotFound quando
// alguma role de access_roles não existe.
func CreateChannelWithOptions(ctx context.Context, actorID, name, channelType, topic string, parentID *string, accessRoles []string) (models.ChannelSummary, error) {
	if parentID != nil && *parentID == "" {
		parentID = nil
	}
	if channelType == "" {
		channelType = "text"
	}
	if channelType != "text" && channelType != "category" && channelType != "voice" {
		return models.ChannelSummary{}, ErrInvalidInput
	}
	if name == "" || utf8.RuneCountInString(name) > maxChannelNameLength {
		return models.ChannelSummary{}, ErrInvalidInput
	}
	if utf8.RuneCountInString(topic) > maxChannelTopicLength {
		return models.ChannelSummary{}, ErrInvalidInput
	}
	if channelType == "category" && topic != "" {
		return models.ChannelSummary{}, ErrInvalidInput
	}
	if channelType == "category" && parentID != nil {
		return models.ChannelSummary{}, ErrNestedCategory
	}

	count, err := storage.CountChannels(ctx)
	if err != nil {
		return models.ChannelSummary{}, err
	}
	if count >= maxChannels {
		return models.ChannelSummary{}, ErrChannelLimitReached
	}

	channel, err := storage.CreateChannelWithOptions(ctx, name, channelType, topic, parentID, accessRoles)
	switch {
	case errors.Is(err, storage.ErrUniqueViolation):
		return models.ChannelSummary{}, ErrChannelNameTaken
	case errors.Is(err, storage.ErrCategoryNotFound):
		return models.ChannelSummary{}, ErrCategoryNotFound
	case errors.Is(err, storage.ErrInitialChannelRoleNotFound):
		return models.ChannelSummary{}, ErrRoleNotFound
	case err != nil:
		return models.ChannelSummary{}, err
	}

	metadata := map[string]any{
		"name": name,
		"type": channelType,
	}
	// As permissões iniciais entram no audit da criação: sem isso, um canal
	// criado já restrito não deixaria rastro de quem definiu o acesso (o
	// PUT de permissões registra channel_perm_update à parte).
	if channel.ParentID != nil {
		metadata["parent_id"] = *channel.ParentID
	}
	if len(channel.Permissions) > 0 {
		roles := make([]string, 0, len(channel.Permissions))
		for roleID := range channel.Permissions {
			roles = append(roles, roleID)
		}
		sort.Strings(roles)
		metadata["access_roles"] = roles
	}
	RecordAudit(ctx, AuditEntry{
		ActorID:    actorID,
		Action:     ActionChannelCreate,
		EntityType: EntityChannel,
		EntityID:   &channel.ID,
		Metadata:   metadata,
	})

	// Reconsulta a visão summary para que a resposta da criação tenha a
	// mesma forma da listagem (permissões expandidas e last_message).
	return storage.GetChannelSummary(ctx, channel.ID)
}

// moveMetadata monta o metadata do audit de mudança de posição. A categoria
// só entra quando a requisição a trocou, para o audit distinguir "moveu e
// mudou de categoria" de "só reordenou".
func moveMetadata(oldPosition, newPosition int, requestedParent, parent *string) map[string]any {
	metadata := map[string]any{
		"old_position": oldPosition,
		"new_position": newPosition,
	}
	if requestedParent != nil {
		if parent != nil {
			metadata["parent_id"] = *parent
		} else {
			metadata["parent_id"] = nil
		}
	}
	return metadata
}

// UpdateChannel renomeia um canal pelo id e, opcionalmente, atualiza o topic
// (README: PUT /channels/:channel_id).
// Topic nil não altera o tópico; Topic não-nil define o tópico (string vazia
// limpa o tópico). O topic é válido apenas para canais de texto (máx 512
// caracteres).
// Retorna ErrInvalidInput quando o nome está vazio ou acima de 32
// caracteres, quando o topic excede 512 caracteres ou quando um canal
// category recebe topic, ErrChannelNotFound quando o canal não existe e
// ErrChannelNameTaken quando o nome já está em uso.
func UpdateChannel(ctx context.Context, actorID, id, name string, topic *string) (models.ChannelSummary, error) {
	if id == "" {
		return models.ChannelSummary{}, ErrChannelNotFound
	}
	if name == "" || utf8.RuneCountInString(name) > maxChannelNameLength {
		return models.ChannelSummary{}, ErrInvalidInput
	}

	channel, err := storage.GetChannelByID(ctx, id)
	if errors.Is(err, storage.ErrNotFound) {
		return models.ChannelSummary{}, ErrChannelNotFound
	}
	if err != nil {
		return models.ChannelSummary{}, err
	}
	if channel.Type == "dm" {
		return models.ChannelSummary{}, ErrChannelNotFound
	}

	if topic != nil {
		if utf8.RuneCountInString(*topic) > maxChannelTopicLength {
			return models.ChannelSummary{}, ErrInvalidInput
		}
		if channel.Type == "category" && *topic != "" {
			return models.ChannelSummary{}, ErrInvalidInput
		}
	}

	if _, err := storage.UpdateChannel(ctx, id, name, topic); err != nil {
		if errors.Is(err, storage.ErrUniqueViolation) {
			return models.ChannelSummary{}, ErrChannelNameTaken
		}
		if errors.Is(err, storage.ErrNotFound) {
			return models.ChannelSummary{}, ErrChannelNotFound
		}
		return models.ChannelSummary{}, err
	}

	channelMeta := map[string]any{"name": name}
	if topic != nil {
		channelMeta["topic"] = *topic
	}
	RecordAudit(ctx, AuditEntry{
		ActorID:    actorID,
		Action:     ActionChannelUpdate,
		EntityType: EntityChannel,
		EntityID:   &id,
		Metadata:   channelMeta,
	})

	// Reconsulta a visão summary para que a resposta da edição tenha a
	// mesma forma da listagem (permissões expandidas e last_message).
	return storage.GetChannelSummary(ctx, id)
}

// ChangeChannelPosition move um canal para newPosition e recalcula as
// posições dos demais canais do servidor
// (README: PUT /channels/:channel_id/change_position).
// Retorna ErrInvalidInput quando as posições são inválidas,
// ErrChannelNotFound quando o canal não existe e
// ErrChannelPositionConflict quando o canal não está em old_position.
func ChangeChannelPosition(ctx context.Context, actorID, channelID string, oldPosition, newPosition int) (models.ChannelSummary, error) {
	return ChangeChannelPositionWithParent(ctx, actorID, channelID, oldPosition, newPosition, nil)
}

// ChangeChannelPositionWithParent move o canal como ChangeChannelPosition e
// troca a categoria dele na mesma transação (README: campo opcional
// parent_id de PUT /channels/:channel_id/change_position): nil mantém a
// categoria, string vazia tira o canal da categoria e um id o coloca nela.
// Além dos erros de ChangeChannelPosition, retorna ErrNestedCategory quando
// o canal movido é uma categoria e recebe uma categoria, e
// ErrCategoryNotFound quando parent_id não é uma categoria existente.
func ChangeChannelPositionWithParent(ctx context.Context, actorID, channelID string, oldPosition, newPosition int, parentID *string) (models.ChannelSummary, error) {
	if channelID == "" {
		return models.ChannelSummary{}, ErrChannelNotFound
	}
	if oldPosition < 1 || newPosition < 1 {
		return models.ChannelSummary{}, ErrInvalidInput
	}
	current, err := storage.GetChannelByID(ctx, channelID)
	if errors.Is(err, storage.ErrNotFound) || (err == nil && current.Type == "dm") {
		return models.ChannelSummary{}, ErrChannelNotFound
	}
	if err != nil {
		return models.ChannelSummary{}, err
	}
	if parentID != nil && *parentID != "" && current.Type == "category" {
		return models.ChannelSummary{}, ErrNestedCategory
	}

	channel, err := storage.ChangeChannelPositionWithParent(ctx, channelID, oldPosition, newPosition, parentID)
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return models.ChannelSummary{}, ErrChannelNotFound
	case errors.Is(err, storage.ErrCategoryNotFound):
		return models.ChannelSummary{}, ErrCategoryNotFound
	case errors.Is(err, storage.ErrPositionConflict):
		return models.ChannelSummary{}, ErrChannelPositionConflict
	case errors.Is(err, storage.ErrInvalidPosition):
		return models.ChannelSummary{}, ErrInvalidInput
	case err != nil:
		return models.ChannelSummary{}, err
	}

	RecordAudit(ctx, AuditEntry{
		ActorID:    actorID,
		Action:     ActionChannelMovePosition,
		EntityType: EntityChannel,
		EntityID:   &channel.ID,
		Metadata:   moveMetadata(oldPosition, newPosition, parentID, channel.ParentID),
	})

	// Reconsulta a visão summary para que a resposta tenha a mesma forma da
	// listagem (permissões expandidas e last_message).
	return storage.GetChannelSummary(ctx, channel.ID)
}

// DeleteChannel exclui um canal pelo id (README: 204 when successful).
// Retorna ErrChannelNotFound quando o canal não existe. Canais de voz têm a
// sala de voz destruída após a exclusão (webrtc.DestroyRoom — fecha as
// PeerConnections e notifica os membros).
func DeleteChannel(ctx context.Context, actorID, id string) error {
	if id == "" {
		return ErrChannelNotFound
	}

	channel, err := storage.GetChannelByID(ctx, id)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return ErrChannelNotFound
		}
		return err
	}
	if channel.Type == "dm" {
		return ErrChannelNotFound
	}

	if err := storage.DeleteChannel(ctx, id); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return ErrChannelNotFound
		}
		return err
	}

	RecordAudit(ctx, AuditEntry{
		ActorID:    actorID,
		Action:     ActionChannelDelete,
		EntityType: EntityChannel,
		EntityID:   &id,
	})

	// Derruba a sala de voz (se existir) — o manager é global e nil-safe.
	if m := webrtc.GetManager(); m != nil {
		m.DestroyRoom(id)
	}

	return nil
}

// GetChannelPermissions retorna as permissões de um canal expandidas por
// role, com o nome de cada role (README: GET /channels/:channel_id/permissions).
// Retorna ErrChannelNotFound quando o canal não existe.
func GetChannelPermissions(ctx context.Context, channelID string) ([]models.ChannelPermissionEntry, error) {
	if channelID == "" {
		return nil, ErrChannelNotFound
	}

	channel, err := storage.GetChannelByID(ctx, channelID)
	if errors.Is(err, storage.ErrNotFound) || (err == nil && channel.Type == "dm") {
		return nil, ErrChannelNotFound
	}
	if err != nil {
		return nil, err
	}
	summary, err := storage.GetChannelSummary(ctx, channelID)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, ErrChannelNotFound
	}
	if err != nil {
		return nil, err
	}

	return summary.Permissions, nil
}

// CanReadChannel verifica se o usuário pode ler o canal (permissão
// read_channel, mesma regra de ListMessages: o dono do servidor sempre pode
// e em canais sem roles definidas a leitura é livre).
// Retorna ErrChannelNotFound quando o canal não existe e
// ErrPermissionDenied quando o usuário não tem permissão.
func CanReadChannel(ctx context.Context, channelID, userID string) error {
	if channelID == "" {
		return ErrChannelNotFound
	}

	channel, err := storage.GetChannelByID(ctx, channelID)
	if errors.Is(err, storage.ErrNotFound) {
		return ErrChannelNotFound
	}
	if err != nil {
		return err
	}

	allowed, err := userHasChannelPermission(ctx, channel, userID, true, func(p models.ChannelPermission) bool {
		return p.ReadChannel
	})
	if err != nil {
		return err
	}
	if !allowed {
		return ErrPermissionDenied
	}

	return nil
}

// ChannelReaders retorna quais dos usuários informados podem ler o canal
// (permissão read_channel, mesma regra de ListMessages: o dono do servidor
// sempre pode ler e em canais sem roles definidas a leitura é livre para
// todos). Usado para autorizar quem escuta os eventos de canal via
// WebSocket.
// Retorna ErrChannelNotFound quando o canal não existe.
func ChannelReaders(ctx context.Context, channelID string, userIDs []string) (map[string]bool, error) {
	allowed := make(map[string]bool, len(userIDs))
	if len(userIDs) == 0 {
		return allowed, nil
	}
	if channelID == "" {
		return allowed, ErrChannelNotFound
	}

	channel, err := storage.GetChannelByID(ctx, channelID)
	if errors.Is(err, storage.ErrNotFound) {
		return allowed, ErrChannelNotFound
	}
	if err != nil {
		return allowed, err
	}

	if channel.Type == "dm" {
		return storage.DirectConversationReaders(ctx, channelID, userIDs)
	}

	// Canal aberto (sem roles definidas): leitura livre para todos.
	if len(channel.Permissions) == 0 {
		for _, userID := range userIDs {
			allowed[userID] = true
		}
		return allowed, nil
	}

	server, err := storage.GetServer(ctx)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return allowed, err
	}
	if server.OwnerID != nil {
		for _, userID := range userIDs {
			if userID == *server.OwnerID {
				allowed[userID] = true
			}
		}
	}

	readRoleIDs := make([]string, 0, len(channel.Permissions))
	for roleID, permission := range channel.Permissions {
		if permission.ReadChannel {
			readRoleIDs = append(readRoleIDs, roleID)
		}
	}
	if len(readRoleIDs) == 0 {
		return allowed, nil
	}

	users, err := storage.GetUsersByRoles(ctx, readRoleIDs)
	if err != nil {
		return allowed, err
	}
	for _, userID := range users {
		allowed[userID] = true
	}

	return allowed, nil
}

// UpdateChannelPermissions define as permissões de uma role em um canal
// (README: PUT /channels/:channel_id/permissions/:role_id) e retorna as
// permissões resultantes.
// Retorna ErrChannelNotFound quando o canal não existe e ErrRoleNotFound
// quando a role não existe.
func UpdateChannelPermissions(ctx context.Context, actorID, channelID, roleID string, permission models.ChannelPermission) (models.ChannelPermission, error) {
	if channelID == "" || roleID == "" {
		if channelID == "" {
			return models.ChannelPermission{}, ErrChannelNotFound
		}
		return models.ChannelPermission{}, ErrRoleNotFound
	}

	channel, err := storage.GetChannelByID(ctx, channelID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return models.ChannelPermission{}, ErrChannelNotFound
		}
		return models.ChannelPermission{}, err
	}
	if channel.Type == "dm" {
		return models.ChannelPermission{}, ErrChannelNotFound
	}

	if _, err := storage.GetRoleByID(ctx, roleID); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return models.ChannelPermission{}, ErrRoleNotFound
		}
		return models.ChannelPermission{}, err
	}

	if _, err := storage.UpdateChannelPermissions(ctx, channelID, roleID, permission); err != nil {
		return models.ChannelPermission{}, err
	}
	recheckVoiceAccess(channelID)

	RecordAudit(ctx, AuditEntry{
		ActorID:    actorID,
		Action:     ActionChannelPermUpdate,
		EntityType: EntityChannel,
		EntityID:   &channelID,
		Metadata:   map[string]any{"role_id": roleID},
	})

	return permission, nil
}


// DeleteChannelRolePermission remove apenas o vínculo de permissões da role
// com o canal. Canal e role precisam existir; vínculo ausente é idempotente.
func DeleteChannelRolePermission(ctx context.Context, actorID, channelID, roleID string) error {
	if channelID == "" { return ErrChannelNotFound }
	if roleID == "" { return ErrRoleNotFound }

	channel, err := storage.GetChannelByID(ctx, channelID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) { return ErrChannelNotFound }
		return err
	}
	if channel.Type == "dm" { return ErrChannelNotFound }
	if _, err := storage.GetRoleByID(ctx, roleID); err != nil {
		if errors.Is(err, storage.ErrNotFound) { return ErrRoleNotFound }
		return err
	}
	if err := storage.DeleteChannelRolePermission(ctx, channelID, roleID); err != nil {
		if errors.Is(err, storage.ErrNotFound) { return ErrChannelNotFound }
		return err
	}
	recheckVoiceAccess(channelID)

	RecordAudit(ctx, AuditEntry{
		ActorID: actorID, Action: ActionChannelPermUpdate,
		EntityType: EntityChannel, EntityID: &channelID,
		Metadata: map[string]any{"role_id": roleID, "removed": true},
	})
	return nil
}
