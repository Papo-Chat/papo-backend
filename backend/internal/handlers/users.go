package handlers

import (
	"errors"
	"net/http"
	"os"
	"time"

	"papo/internal/config"
	"papo/internal/middleware"
	"papo/internal/models"
	"papo/internal/services"
	"papo/internal/storage"
	"papo/internal/utils"
	"papo/internal/websocket"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

type profileResponse struct {
	ID              string               `json:"id"`
	Username        string               `json:"username"`
	Nickname        *string              `json:"nickname"`
	AvatarBlob      []byte               `json:"avatar_blob"`
	AvatarFormat    string               `json:"avatar_format"`
	BannerMedia     *string              `json:"banner_media"`
	Description     *string              `json:"description"`
	Status          *string              `json:"status"`
	StatusMessage   *string              `json:"status_message"`
	Typing          *string              `json:"typing"`
	StatusUpdatedAt *time.Time           `json:"status_updated_at"`
	CreatedAt       time.Time            `json:"created_at"`
	Roles           []models.RoleSummary `json:"roles"`
}

// ProfileHandler implementa GET /users/:user_id/profile.
// Qualquer usuário autenticado pode consultar o perfil de qualquer usuário.
func ProfileHandler(baseURL string, c echo.Context) error {
	if _, ok := c.Get(middleware.UserIDContextKey).(string); !ok {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	targetID := c.Param("user_id")
	if targetID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "user_id ausente")
	}

	user, err := services.Profile(c.Request().Context(), targetID)
	switch {
	case errors.Is(err, services.ErrUserNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "usuário não encontrado")
	case err != nil:
		utils.Errorf("request_id=%s falha ao recuperar o perfil do usuário: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao recuperar o perfil do usuário")
	}

	return c.JSON(http.StatusOK, profileResponse{
		ID:              user.ID,
		Username:        user.Username,
		Nickname:        user.Nickname,
		AvatarBlob:      user.AvatarBlob,
		AvatarFormat:    user.AvatarFormat,
		BannerMedia:     user.BannerMedia,
		Description:     user.Description,
		Status:          user.Status,
		StatusMessage:   user.StatusMessage,
		Typing:          user.Typing,
		StatusUpdatedAt: user.StatusUpdatedAt,
		CreatedAt:       user.CreatedAt,
		Roles:           user.Roles,
	})
}

type profileBatchRequest struct {
	IDs []string `json:"ids"`
}

type profileBatchResponse struct {
	Profiles []profileResponse `json:"profiles"`
}

// ProfileBatchHandler implementa POST /users/profile_batch.
// Retorna os perfis dos usuários solicitados (mesma forma do profile
// individual), na ordem da requisição, pulando ids que não existem.
// Máximo de 50 ids por requisição.
func ProfileBatchHandler(baseURL string, c echo.Context) error {
	if _, ok := c.Get(middleware.UserIDContextKey).(string); !ok {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	var req profileBatchRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}
	if len(req.IDs) == 0 {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "campo 'ids' é obrigatório")
	}
	for _, id := range req.IDs {
		if id == "" {
			return utils.SendProblem(c, baseURL, http.StatusBadRequest,
				"invalid-param", "Parâmetro inválido", "ids não podem ser vazios")
		}
	}

	users, err := services.ProfilesBatch(c.Request().Context(), req.IDs)
	switch {
	case errors.Is(err, services.ErrInvalidInput):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "máximo de 50 ids por requisição")
	case err != nil:
		utils.Errorf("request_id=%s falha ao recuperar os perfis dos usuários: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao recuperar os perfis dos usuários")
	}

	profiles := make([]profileResponse, 0, len(users))
	for _, user := range users {
		profiles = append(profiles, profileResponse{
			ID:              user.ID,
			Username:        user.Username,
			Nickname:        user.Nickname,
			AvatarBlob:      user.AvatarBlob,
			AvatarFormat:    user.AvatarFormat,
			BannerMedia:     user.BannerMedia,
			Description:     user.Description,
			Status:          user.Status,
			StatusMessage:   user.StatusMessage,
			Typing:          user.Typing,
			StatusUpdatedAt: user.StatusUpdatedAt,
			CreatedAt:       user.CreatedAt,
			Roles:           user.Roles,
		})
	}

	return c.JSON(http.StatusOK, profileBatchResponse{Profiles: profiles})
}

func UserSummaryBatchHandler(baseURL string, c echo.Context) error {
	if _, ok := c.Get(middleware.UserIDContextKey).(string); !ok {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized, "unauthorized", "Token inválido ou expirado", "token de autenticação ausente, inválido ou expirado")
	}
	var req profileBatchRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest, "invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}
	users, err := services.UserSummariesBatch(c.Request().Context(), req.IDs)
	switch {
	case errors.Is(err, services.ErrInvalidInput):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest, "invalid-param", "Parâmetro inválido", "ids deve conter entre 1 e 1000 ids não vazios")
	case err != nil:
		utils.Errorf("request_id=%s falha ao recuperar resumos dos usuários: %v", c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError, "internal", "Erro interno", "falha ao recuperar resumos dos usuários")
	}
	return c.JSON(http.StatusOK, users)
}

// ListUsersHandler implementa GET /users.
// Os parâmetros de query since (timestamp ISO 8601 para polling de novos
// usuários) e last_id (id do último usuário da página anterior, usado com
// since como cursor exato) são opcionais; máx. 100 usuários por resposta.
func ListUsersHandler(baseURL string, c echo.Context) error {
	if _, ok := c.Get(middleware.UserIDContextKey).(string); !ok {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	var since *time.Time
	if value := c.QueryParam("since"); value != "" {
		parsed, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return utils.SendProblem(c, baseURL, http.StatusBadRequest,
				"invalid-param", "Parâmetro inválido",
				"since deve ser um timestamp ISO 8601")
		}
		since = &parsed
	}
	lastID := c.QueryParam("last_id")

	list, err := services.ListUsersOrdered(c.Request().Context(), since, lastID, c.QueryParam("order"))
	if errors.Is(err, services.ErrInvalidInput) {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest, "invalid-param", "Parâmetro inválido", "order deve ser asc ou desc")
	}
	if err != nil {
		utils.Errorf("request_id=%s falha ao listar usuários: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao listar usuários")
	}

	return c.JSON(http.StatusOK, list)
}

type updateSettingsRequest struct {
	Config models.UserConfig `json:"config"`
}

// UpdateSettingsHandler recebe a configuração completa por PUT ou só a
// preferência de resposta por PATCH /users/settings.
func UpdateSettingsHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok || userID == "" {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	var req updateSettingsRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}

	var settings models.UserSettings
	var err error
	if c.Request().Method == http.MethodPatch {
		if req.Config.NotifyReply == nil {
			return utils.SendProblem(c, baseURL, http.StatusBadRequest,
				"invalid-param", "Parâmetro inválido", "config.notifyReply é obrigatório")
		}
		settings, err = services.UpdateNotifyReply(c.Request().Context(), userID, *req.Config.NotifyReply)
	} else {
		settings, err = services.UpdateSettings(c.Request().Context(), userID, req.Config)
	}
	switch {
	case errors.Is(err, services.ErrInvalidInput):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "campo ausente ou inválido")
	case errors.Is(err, services.ErrUserNotFound):
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	case err != nil:
		utils.Errorf("request_id=%s falha ao atualizar as configurações do usuário: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao atualizar as configurações do usuário")
	}

	websocket.GetHub().SendToUser(userID, websocket.UserSettingsUpdateOutbound{
		Type:     websocket.EventTypeUserSettingsUpdate,
		Settings: settings,
	})
	return c.JSON(http.StatusOK, settings)
}

type updateUserRequest struct {
	Nickname    *string `json:"nickname"`
	Status      *string `json:"status"`
	Description *string `json:"description"`
	// Typing é opcional: ausente (nil) não altera o valor persistido.
	Typing *string `json:"typing"`
}

// UpdateUserHandler implementa PUT /users/:user_id.
func UpdateUserHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok || userID == "" {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	targetID := c.Param("user_id")
	if targetID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "user_id ausente")
	}
	if targetID != userID {
		return utils.SendProblem(c, baseURL, http.StatusForbidden,
			"forbidden", "Acesso negado", "não é possível atualizar o perfil de outro usuário")
	}

	var req updateUserRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}
	if req.Nickname == nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "campo 'nickname' é obrigatório")
	}
	if req.Status == nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "campo 'status' é obrigatório")
	}
	if req.Description == nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "campo 'description' é obrigatório")
	}

	switch err := services.UpdateUser(c.Request().Context(), userID, *req.Nickname, *req.Status, *req.Description, req.Typing); {
	case errors.Is(err, services.ErrInvalidInput):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido",
			"nickname deve ter no máximo 32 caracteres, status no máximo 64 caracteres, description no máximo 512 caracteres e typing no máximo 64 caracteres")
	case errors.Is(err, services.ErrUserNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "usuário não encontrado")
	case err != nil:
		utils.Errorf("request_id=%s falha ao atualizar o perfil do usuário: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao atualizar o perfil do usuário")
	}

	// Notifica os clientes conectados do novo nickname, status e typing
	// (presence_update); se o usuário estiver offline, o estado efêmero é
	// atualizado apenas na próxima conexão.
	websocket.GetHub().UpdateStatusMessage(userID, req.Status, req.Nickname, req.Typing)

	return c.JSON(http.StatusOK, map[string]string{
		"response": "User status updated successfully",
	})
}

type updateStatusRequest struct {
	Status *string `json:"status"`
}

// UpdateStatusHandler implementa PUT /users/:user_id/status.
// Persiste o status do usuário (away/busy; null remove). O status vale
// enquanto o usuário estiver online (presence_update com o status efetivo);
// offline, o status persistido vale na próxima conexão.
func UpdateStatusHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok || userID == "" {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	targetID := c.Param("user_id")
	if targetID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "user_id ausente")
	}
	if targetID != userID {
		return utils.SendProblem(c, baseURL, http.StatusForbidden,
			"forbidden", "Acesso negado", "não é possível atualizar o status de outro usuário")
	}

	var req updateStatusRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}

	switch err := services.UpdateStatus(c.Request().Context(), userID, req.Status); {
	case errors.Is(err, services.ErrInvalidInput):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido",
			"status deve ser away, busy ou null")
	case errors.Is(err, services.ErrUserNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "usuário não encontrado")
	case err != nil:
		utils.Errorf("request_id=%s falha ao atualizar o status do usuário: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao atualizar o status do usuário")
	}

	// Notifica os clientes conectados do novo status (presence_update); se o
	// usuário estiver offline, o valor persistido vale na próxima conexão.
	websocket.GetHub().UpdatePersistedStatus(userID, req.Status)

	return c.JSON(http.StatusOK, map[string]string{
		"response": "User status updated successfully",
	})
}

type updateAvatarRequest struct {
	Avatar       string `json:"avatar"`
	AvatarFormat string `json:"avatar_format"`
}

// UpdateAvatarHandler implementa PUT /users/:user_id/avatar.
func UpdateAvatarHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok || userID == "" {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	targetID := c.Param("user_id")
	if targetID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "user_id ausente")
	}
	if targetID != userID {
		return utils.SendProblem(c, baseURL, http.StatusForbidden,
			"forbidden", "Acesso negado", "não é possível atualizar o avatar de outro usuário")
	}

	var req updateAvatarRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}

	switch err := services.UpdateAvatar(c.Request().Context(), userID, req.Avatar, req.AvatarFormat); {
	case errors.Is(err, services.ErrInvalidInput):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido",
			"avatar inválido: deve ser base64 de um GIF, JPEG/JPG, PNG ou WEBP de até 2MB")
	case errors.Is(err, services.ErrUserNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "usuário não encontrado")
	case err != nil:
		utils.Errorf("request_id=%s falha ao atualizar o avatar do usuário: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao atualizar o avatar do usuário")
	}

	// Notifica os clientes conectados da atualização do avatar (avatar_update).
	websocket.GetHub().Broadcast(websocket.AvatarUpdateOutbound{
		Type:   websocket.EventTypeAvatarUpdate,
		UserID: userID,
	})

	return c.JSON(http.StatusOK, map[string]string{
		"response": "User avatar updated successfully",
	})
}

// GetUserAvatarHandler implementa GET /users/:user_id/avatar (público, sem
// JWT). Serve SOMENTE a imagem de avatar do usuário a partir do storage
// content-addressable: é o endpoint de mídia do backend para consumidores
// externos (bot bridge), que precisam de uma URL absoluta que o Discord
// consiga buscar sem cookie de sessão. Outros mídia (attachments, banners)
// continuam autenticadas em GET /media/:sha_hash.
func GetUserAvatarHandler(baseURL string, c echo.Context) error {
	userID := c.Param("user_id")
	if _, err := uuid.Parse(userID); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "usuário não encontrado")
	}

	media, filePath, err := services.GetUserAvatar(c.Request().Context(), userID)
	switch {
	case errors.Is(err, services.ErrUserNotFound),
		errors.Is(err, services.ErrAvatarNotFound),
		errors.Is(err, services.ErrMediaNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "avatar não encontrado")
	case err != nil:
		utils.Errorf("request_id=%s falha ao buscar o avatar do usuário: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao buscar o avatar do usuário")
	}

	file, err := os.Open(filePath)
	if errors.Is(err, os.ErrNotExist) {
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "avatar não encontrado")
	}
	if err != nil {
		utils.Errorf("request_id=%s falha ao abrir o blob do avatar: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao buscar o avatar do usuário")
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		utils.Errorf("request_id=%s falha ao ler o blob do avatar: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao buscar o avatar do usuário")
	}

	resp := c.Response()
	resp.Header().Set(echo.HeaderContentType, media.MimeType)
	resp.Header().Set(echo.HeaderContentDisposition, "inline")
	// A URL é por user_id (não por sha), então o cache precisa ser curto o
	// suficiente para refletir trocas de avatar.
	resp.Header().Set("Cache-Control", "public, max-age=3600")

	// ServeContent trata Range requests e If-Modified-Since (304).
	http.ServeContent(resp, c.Request(), userID, info.ModTime(), file)

	return nil
}

type updateBannerRequest struct {
	Banner       string `json:"banner"`
	BannerFormat string `json:"banner_format"`
}

// UpdateBannerHandler implementa PUT /users/:user_id/banner.
func UpdateBannerHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok || userID == "" {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	targetID := c.Param("user_id")
	if targetID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "user_id ausente")
	}
	if targetID != userID {
		return utils.SendProblem(c, baseURL, http.StatusForbidden,
			"forbidden", "Acesso negado", "não é possível atualizar o banner de outro usuário")
	}

	var req updateBannerRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}

	switch err := services.UpdateBanner(c.Request().Context(), userID, req.Banner, req.BannerFormat); {
	case errors.Is(err, services.ErrInvalidInput):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido",
			"banner inválido: deve ser base64 de um GIF, JPEG/JPG, PNG ou WEBP de até 2MB")
	case errors.Is(err, services.ErrUserNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "usuário não encontrado")
	case err != nil:
		utils.Errorf("request_id=%s falha ao atualizar o banner do usuário: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao atualizar o banner do usuário")
	}

	return c.JSON(http.StatusOK, map[string]string{
		"response": "User banner updated successfully",
	})
}

type banUserRequest struct {
	UserID   string `json:"user_id"`
	BanState *bool  `json:"ban_state"`
}

// BanUserHandler implementa PUT /users/:user_id/ban.
// Permissão: dono de algum servidor ou role `manage_server`
// (middleware RequireServerOwnerOrManageServer). O id da URL é o autoritativo.
func BanUserHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	targetID := c.Param("user_id")
	if targetID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "user_id ausente")
	}

	var req banUserRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}
	if req.BanState == nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "campo 'ban_state' é obrigatório")
	}

	if err := services.BanUser(c.Request().Context(), userID, targetID, *req.BanState); err != nil {
		switch {
		case errors.Is(err, services.ErrUserNotFound):
			return utils.SendProblem(c, baseURL, http.StatusNotFound,
				"not-found", "Recurso não encontrado", "usuário não encontrado")
		case errors.Is(err, services.ErrServerOwner):
			return utils.SendProblem(c, baseURL, http.StatusConflict,
				"conflict", "Ação proibida", "usuário dono do servidor")
		default:
			utils.Errorf("request_id=%s falha ao alterar o estado de banimento do usuário: %v",
				c.Request().Header.Get(echo.HeaderXRequestID), err)
			return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
				"internal", "Erro interno", "falha ao alterar o estado de banimento do usuário")
		}
	}

	if *req.BanState {
		// A revogação no banco invalida os tokens; encerra também os WebSockets
		// ativos, começando pelo usuário banido para não depender da busca por IP.
		disconnected := websocket.GetHub().DisconnectUser(targetID)
		if disconnected > 0 {
			utils.Infof("request_id=%s usuário banido %s: %d websocket(s) encerrado(s)",
				c.Request().Header.Get(echo.HeaderXRequestID), targetID, disconnected)
		}

		target, err := storage.GetUserByID(c.Request().Context(), targetID)
		if err != nil {
			utils.Errorf("request_id=%s falha ao recuperar IP do usuário banido %s: %v",
				c.Request().Header.Get(echo.HeaderXRequestID), targetID, err)
		} else if target.LastIP != nil && *target.LastIP != "" {
			userIDs, lookupErr := storage.ListUserIDsByIP(c.Request().Context(), *target.LastIP)
			if lookupErr != nil {
				utils.Errorf("request_id=%s falha ao buscar contas pelo IP do usuário banido %s: %v",
					c.Request().Header.Get(echo.HeaderXRequestID), targetID, lookupErr)
			} else {
				for _, id := range userIDs {
					if id == targetID {
						continue
					}
					disconnected := websocket.GetHub().DisconnectUser(id)
					if disconnected > 0 {
						utils.Infof("request_id=%s banimento do usuário %s: %d websocket(s) encerrado(s) da conta %s",
							c.Request().Header.Get(echo.HeaderXRequestID), targetID, disconnected, id)
					}
				}
			}
		}
	}

	return c.JSON(http.StatusOK, map[string]string{
		"response": "User state changed successfully",
	})
}

type resetUserResponse struct {
	ResetURL  string    `json:"reset_url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ResetUserHandler implementa POST /users/:user_id/reset.
// O endpoint administrativo não altera a senha diretamente: gera um link de
// uso único para ser entregue ao usuário.
func ResetUserHandler(baseURL string, c echo.Context) error {
	actorID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok || actorID == "" {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	targetID := c.Param("user_id")
	if targetID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "user_id ausente")
	}

	if actorID == targetID {
		err := services.ResetUserPassword(c.Request().Context(), actorID, targetID)
		switch {
		case errors.Is(err, services.ErrUserNotFound):
			return utils.SendProblem(c, baseURL, http.StatusNotFound,
				"not-found", "Recurso não encontrado", "usuário não encontrado")
		case err != nil:
			return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
				"internal", "Erro interno", "falha ao preparar troca de senha")
		}
		return c.JSON(http.StatusOK, map[string]string{"response": "User password is set to reset"})
	}

	link, err := services.CreatePasswordResetLink(c.Request().Context(), actorID, targetID)
	switch {
	case errors.Is(err, services.ErrUserNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "usuário não encontrado")
	case err != nil:
		utils.Errorf("request_id=%s falha ao criar link de reset de senha: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao criar link de reset de senha")
	}

	return c.JSON(http.StatusOK, resetUserResponse{
		ResetURL:  link.URL,
		ExpiresAt: link.ExpiresAt,
	})
}

type changePasswordRequest struct {
	Password string `json:"password"`
}

// ChangePasswordHandler implementa PUT /users/:user_id/password.
// Somente o próprio usuário pode alterar a senha; a flag de reset de senha
// é reiniciada junto com a troca (README).
func ChangePasswordHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok || userID == "" {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	targetID := c.Param("user_id")
	if targetID == "" {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "user_id ausente")
	}
	if targetID != userID {
		return utils.SendProblem(c, baseURL, http.StatusForbidden,
			"forbidden", "Acesso negado", "não é possível alterar a senha de outro usuário")
	}

	var req changePasswordRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}

	cfg := config.LoadConfig()
	err := services.ChangePassword(c.Request().Context(), userID, req.Password)
	if resp, ok := passwordPolicyResponse(c, baseURL, err, cfg.MinPasswordLength); ok {
		return resp
	}
	switch {
	case errors.Is(err, services.ErrInvalidInput):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "campo 'password' é obrigatório")
	case errors.Is(err, services.ErrUserNotReset):
		return utils.SendProblem(c, baseURL, http.StatusConflict,
			"no-reset-password", "Ação proibida", "reset_password ausente")
	case errors.Is(err, services.ErrUserNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "usuário não encontrado")
	case err != nil:
		utils.Errorf("request_id=%s falha ao alterar a senha do usuário: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao alterar a senha do usuário")
	}

	return c.JSON(http.StatusOK, map[string]string{
		"response": "User password updated successfully",
	})
}
