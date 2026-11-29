package handlers

import (
	"errors"
	"net/http"

	"papo/internal/middleware"
	"papo/internal/models"
	"papo/internal/services"
	"papo/internal/storage"
	"papo/internal/utils"
	"papo/internal/websocket"

	"github.com/labstack/echo/v4"
)

type channelListResponse struct {
	Channels []models.ChannelSummary `json:"channels"`
}

// ListChannelsHandler implementa GET /channels.
func ListChannelsHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok || userID == "" {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	channels, err := services.ListChannels(c.Request().Context(), userID)
	if err != nil {
		utils.Errorf("request_id=%s falha ao listar canais: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao listar canais")
	}

	return c.JSON(http.StatusOK, channelListResponse{Channels: channels})
}

// createChannelRequest é o corpo de POST /channels. ParentID e AccessRoles
// são opcionais: ausentes, o canal nasce sem categoria e aberto, como antes.
type createChannelRequest struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Topic       string   `json:"topic"`
	ParentID    *string  `json:"parent_id"`
	AccessRoles []string `json:"access_roles"`
}

// CreateChannelHandler implementa POST /channels.
func CreateChannelHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	var req createChannelRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}

	channel, err := services.CreateChannelWithOptions(c.Request().Context(), userID,
		req.Name, req.Type, req.Topic, req.ParentID, req.AccessRoles)
	switch {
	case errors.Is(err, services.ErrInvalidInput):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido",
			"name é obrigatório e deve ter no máximo 32 caracteres; type deve ser 'text', 'category' ou 'voice'; topic tem no máximo 512 caracteres e é válido apenas para canais de texto")
	case errors.Is(err, services.ErrNestedCategory):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "categorias não ficam dentro de outra categoria")
	case errors.Is(err, services.ErrCategoryNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "categoria não encontrada")
	case errors.Is(err, services.ErrRoleNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "role não encontrada")
	case errors.Is(err, services.ErrChannelLimitReached):
		return utils.SendProblem(c, baseURL, http.StatusConflict,
			"channel-limit-reached", "Limite de canais atingido",
			"o número máximo de canais (500) já foi atingido")
	case errors.Is(err, services.ErrChannelNameTaken):
		return utils.SendProblem(c, baseURL, http.StatusConflict,
			"channel-name-taken", "Nome de canal já existe",
			"o nome informado já está em uso")
	case err != nil:
		utils.Errorf("request_id=%s falha ao criar canal: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao criar o canal")
	}

	// Distribui a criação aos clientes conectados (evento channel_create).
	websocket.GetHub().Broadcast(websocket.ChannelCreateOutbound{
		Type:        websocket.EventTypeChannelCreate,
		ChannelID:   channel.ID,
		Name:        channel.Name,
		Position:    channel.Position,
		ChannelType: channel.Type,
		Topic:       channel.Topic,
		ParentID:    channel.ParentID,
	})

	return c.JSON(http.StatusCreated, channel)
}

type updateChannelRequest struct {
	Name  string  `json:"name"`
	Topic *string `json:"topic"`
}

// UpdateChannelHandler implementa PUT /channels/:channel_id.
// Permissão: dono do servidor ou role `manage_channels`
// (middleware RequireManageChannels).
func UpdateChannelHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	channelID := c.Param("channel_id")
	if channelID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "channel_id ausente")
	}

	var req updateChannelRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}

	channel, err := services.UpdateChannel(c.Request().Context(), userID, channelID, req.Name, req.Topic)
	switch {
	case errors.Is(err, services.ErrInvalidInput):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido",
			"name é obrigatório e deve ter no máximo 32 caracteres; topic tem no máximo 512 caracteres e é válido apenas para canais de texto")
	case errors.Is(err, services.ErrChannelNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "canal não encontrado")
	case errors.Is(err, services.ErrChannelNameTaken):
		return utils.SendProblem(c, baseURL, http.StatusConflict,
			"channel-name-taken", "Nome de canal já existe",
			"o nome informado já está em uso")
	case err != nil:
		utils.Errorf("request_id=%s falha ao atualizar canal: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao atualizar o canal")
	}

	// Distribui a edição aos clientes conectados (evento channel_update).
	websocket.GetHub().Broadcast(websocket.ChannelUpdateOutbound{
		Type:      websocket.EventTypeChannelUpdate,
		ChannelID: channel.ID,
		Name:      channel.Name,
		Position:  channel.Position,
		Topic:     channel.Topic,
		ParentID:  channel.ParentID,
	})

	return c.JSON(http.StatusOK, channel)
}

// DeleteChannelHandler implementa DELETE /channels/:channel_id.
func DeleteChannelHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	channelID := c.Param("channel_id")
	if channelID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "channel_id ausente")
	}

	err := services.DeleteChannel(c.Request().Context(), userID, channelID)
	switch {
	case errors.Is(err, services.ErrChannelNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "canal não encontrado")
	case err != nil:
		utils.Errorf("request_id=%s falha ao excluir canal: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao excluir o canal")
	}

	// Distribui a exclusão aos clientes conectados (evento channel_delete).
	websocket.GetHub().Broadcast(websocket.ChannelDeleteOutbound{
		Type:      websocket.EventTypeChannelDelete,
		ChannelID: channelID,
	})

	return c.NoContent(http.StatusNoContent)
}

type channelPermissionsResponse struct {
	ChannelID   string                          `json:"channel_id"`
	Permissions []models.ChannelPermissionEntry `json:"permissions"`
}

// GetChannelPermissionsHandler implementa
// GET /channels/:channel_id/permissions.
func GetChannelPermissionsHandler(baseURL string, c echo.Context) error {
	channelID := c.Param("channel_id")
	if channelID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "channel_id ausente")
	}

	permissions, err := services.GetChannelPermissions(c.Request().Context(), channelID)
	switch {
	case errors.Is(err, services.ErrChannelNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "canal não encontrado")
	case err != nil:
		utils.Errorf("request_id=%s falha ao recuperar permissões do canal: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao recuperar as permissões do canal")
	}

	return c.JSON(http.StatusOK, channelPermissionsResponse{
		ChannelID:   channelID,
		Permissions: permissions,
	})
}

type updateChannelPermissionsRequest struct {
	Permissions models.ChannelPermission `json:"permissions"`
}

type updateChannelPermissionsResponse struct {
	ChannelID   string                   `json:"channel_id"`
	RoleID      string                   `json:"role_id"`
	Permissions models.ChannelPermission `json:"permissions"`
}

// UpdateChannelPermissionsHandler implementa
// PUT /channels/:channel_id/permissions/:role_id.
func UpdateChannelPermissionsHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	channelID := c.Param("channel_id")
	if channelID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "channel_id ausente")
	}
	roleID := c.Param("role_id")
	if roleID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "role_id ausente")
	}

	var req updateChannelPermissionsRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}

	permissions, err := services.UpdateChannelPermissions(c.Request().Context(), userID, channelID, roleID, req.Permissions)
	switch {
	case errors.Is(err, services.ErrChannelNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "canal não encontrado")
	case errors.Is(err, services.ErrRoleNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "role não encontrada")
	case err != nil:
		utils.Errorf("request_id=%s falha ao atualizar permissões do canal: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao atualizar as permissões do canal")
	}

	broadcastChannelPermissionsChanged(c, channelID)

	return c.JSON(http.StatusOK, updateChannelPermissionsResponse{
		ChannelID:   channelID,
		RoleID:      roleID,
		Permissions: permissions,
	})
}

// broadcastChannelPermissionsChanged distribui channel_update aos clientes
// conectados depois que as permissões de uma role em um canal mudam
// (PUT /channels/:channel_id/permissions/:role_id e
// DELETE /channels/:channel_id/role/:role_id).
//
// Sem este evento, a mudança de permissões era a única alteração de canal
// que não chegava aos clientes: quem estava conectado continuava com as
// permissões antigas (canal oculto ou visível indevidamente, envio liberado
// ou bloqueado) até reconectar. Criar, editar, mover e excluir canal já
// distribuem seus eventos.
//
// O evento não carrega as permissões; o cliente que precisa delas recarrega
// GET /channels, que já as devolve. A escrita já foi confirmada quando este
// helper roda: se a leitura do canal falhar, só o aviso aos clientes é
// perdido (fica registrado no log) e a resposta HTTP não muda.
func broadcastChannelPermissionsChanged(c echo.Context, channelID string) {
	channel, err := storage.GetChannelByID(c.Request().Context(), channelID)
	if err != nil {
		utils.Errorf("request_id=%s falha ao carregar o canal para distribuir channel_update: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return
	}

	websocket.GetHub().Broadcast(websocket.ChannelUpdateOutbound{
		Type:      websocket.EventTypeChannelUpdate,
		ChannelID: channel.ID,
		Name:      channel.Name,
		Position:  channel.Position,
		Topic:     channel.Topic,
		ParentID:  channel.ParentID,
	})
}

// changeChannelPositionRequest é o corpo de
// PUT /channels/:channel_id/change_position. ParentID é opcional: ausente
// mantém a categoria, "" tira o canal da categoria e um id o coloca nela.
type changeChannelPositionRequest struct {
	OldPosition int     `json:"old_position"`
	NewPosition int     `json:"new_position"`
	ParentID    *string `json:"parent_id"`
}

// ChangeChannelPositionHandler implementa
// PUT /channels/:channel_id/change_position.
// Permissão: dono do servidor ou role `manage_channels`
// (middleware RequireManageChannels).
func ChangeChannelPositionHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	channelID := c.Param("channel_id")
	if channelID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "channel_id ausente")
	}

	var req changeChannelPositionRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}

	channel, err := services.ChangeChannelPositionWithParent(c.Request().Context(), userID,
		channelID, req.OldPosition, req.NewPosition, req.ParentID)
	switch {
	case errors.Is(err, services.ErrInvalidInput):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido",
			"old_position e new_position devem ser posições válidas (1 até o número de canais)")
	case errors.Is(err, services.ErrNestedCategory):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "categorias não ficam dentro de outra categoria")
	case errors.Is(err, services.ErrChannelNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "canal não encontrado")
	case errors.Is(err, services.ErrCategoryNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "categoria não encontrada")
	case errors.Is(err, services.ErrChannelPositionConflict):
		return utils.SendProblem(c, baseURL, http.StatusConflict,
			"channel-position-conflict", "Posição do canal desatualizada",
			"a posição atual do canal não corresponde à old_position informada")
	case err != nil:
		utils.Errorf("request_id=%s falha ao mudar a posição do canal: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao mudar a posição do canal")
	}

	// Distribui a mudança de posição (e de categoria, quando houver) aos
	// clientes conectados (evento channel_update).
	websocket.GetHub().Broadcast(websocket.ChannelUpdateOutbound{
		Type:      websocket.EventTypeChannelUpdate,
		ChannelID: channel.ID,
		Name:      channel.Name,
		Position:  channel.Position,
		Topic:     channel.Topic,
		ParentID:  channel.ParentID,
	})

	return c.JSON(http.StatusOK, channel)
}


// DeleteChannelRoleHandler implementa DELETE /channels/:channel_id/role/:role_id.
func DeleteChannelRoleHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok || userID == "" {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized, "unauthorized", "Token inválido ou expirado", "token de autenticação ausente, inválido ou expirado")
	}
	channelID, roleID := c.Param("channel_id"), c.Param("role_id")
	if channelID == "" || roleID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest, "invalid-param", "Parâmetro inválido", "channel_id e role_id são obrigatórios")
	}
	err := services.DeleteChannelRolePermission(c.Request().Context(), userID, channelID, roleID)
	switch {
	case errors.Is(err, services.ErrChannelNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound, "not-found", "Recurso não encontrado", "canal não encontrado")
	case errors.Is(err, services.ErrRoleNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound, "not-found", "Recurso não encontrado", "role não encontrada")
	case err != nil:
		utils.Errorf("request_id=%s falha ao remover role do canal: %v", c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError, "internal", "Erro interno", "falha ao remover role do canal")
	}
	broadcastChannelPermissionsChanged(c, channelID)
	return c.NoContent(http.StatusNoContent)
}
