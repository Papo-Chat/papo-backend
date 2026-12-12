package handlers

import (
	"errors"
	"net/http"
	"strings"

	"papo/internal/middleware"
	"papo/internal/services"
	"papo/internal/utils"

	"github.com/labstack/echo/v4"
)

// pushDeviceRequest é o corpo de PUT/DELETE /users/me/push-device.
// `provider` é opcional e padrão "fcm". `app_id` é o app que gerou o token (no
// FCM, o ID do projeto Firebase), obrigatório no PUT: o servidor só aceita
// apps com credencial no papo-push (senão 400 push-app-unsupported).
type pushDeviceRequest struct {
	Token      string `json:"token"`
	Platform   string `json:"platform"`
	DeviceName string `json:"device_name"`
	Provider   string `json:"provider"`
	AppID      string `json:"app_id"`
	DataOnly   bool   `json:"data_only"`
}

// RegisterPushDeviceHandler implementa PUT /users/me/push-device.
// Registro (upsert) do dispositivo do usuário autenticado. O user_id nunca
// vem do cliente — é o usuário autenticado.
func RegisterPushDeviceHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok || userID == "" {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	var req pushDeviceRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}

	_, err := services.RegisterPushDevice(c.Request().Context(), userID,
		req.Token, req.Platform, req.Provider, req.AppID, req.DeviceName, req.DataOnly)
	var unsupported *services.PushAppUnsupportedError
	switch {
	case errors.Is(err, services.ErrPushTokenInvalid):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "campo 'token' é obrigatório e inválido")
	case errors.Is(err, services.ErrPushPlatformInvalid):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "campo 'platform' deve ser android ou ios")
	case errors.Is(err, services.ErrPushDataOnlyInvalid):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "campo 'data_only' só é aceito no Android")
	case errors.Is(err, services.ErrPushDeviceNameInvalid):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "campo 'device_name' excede o tamanho máximo")
	case errors.Is(err, services.ErrPushAppIDInvalid):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido",
			"campo 'app_id' é obrigatório (no FCM, o ID do projeto Firebase do app)")
	case errors.As(err, &unsupported):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"push-app-unsupported", "App de push não suportado",
			pushAppUnsupportedDetail(unsupported.Accepted))
	case err != nil:
		utils.Errorf("request_id=%s falha ao registrar o dispositivo de push do usuário %s: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), userID, err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao registrar o dispositivo de push")
	}

	return c.NoContent(http.StatusNoContent)
}

// pushAppUnsupportedDetail diz ao cliente que o servidor não envia push ao app
// dele e quais apps ("provider/app_id") aceita.
func pushAppUnsupportedDetail(accepted []string) string {
	if len(accepted) == 0 {
		return "este servidor não envia push a nenhum app"
	}
	return "este servidor só envia push aos apps: " + strings.Join(accepted, ", ")
}

// RemovePushDeviceHandler implementa DELETE /users/me/push-device.
// Remove o dispositivo do usuário autenticado por token.
func RemovePushDeviceHandler(baseURL string, c echo.Context) error {
	userID, ok := c.Get(middleware.UserIDContextKey).(string)
	if !ok || userID == "" {
		return utils.SendProblem(c, baseURL, http.StatusUnauthorized,
			"unauthorized", "Token inválido ou expirado",
			"token de autenticação ausente, inválido ou expirado")
	}

	var req pushDeviceRequest
	if err := c.Bind(&req); err != nil {
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "corpo da requisição inválido")
	}

	err := services.RemovePushDevice(c.Request().Context(), userID, req.Token)
	switch {
	case errors.Is(err, services.ErrPushTokenInvalid):
		return utils.SendProblem(c, baseURL, http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "campo 'token' é obrigatório")
	case errors.Is(err, services.ErrPushDeviceNotFound):
		return utils.SendProblem(c, baseURL, http.StatusNotFound,
			"not-found", "Recurso não encontrado", "dispositivo não encontrado")
	case err != nil:
		utils.Errorf("request_id=%s falha ao remover o dispositivo de push do usuário %s: %v",
			c.Request().Header.Get(echo.HeaderXRequestID), userID, err)
		return utils.SendProblem(c, baseURL, http.StatusInternalServerError,
			"internal", "Erro interno", "falha ao remover o dispositivo de push")
	}

	return c.NoContent(http.StatusNoContent)
}
