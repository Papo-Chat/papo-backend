// Serve only the selected local picture from the authorized embed. A picture ID
// from another card or a previous revision cannot select an arbitrary blob.
package handlers

import (
	"errors"
	"net/http"
	"os"

	"papo/internal/middleware"
	"papo/internal/services"
	"papo/internal/utils"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

func GetEmbedPictureHandler(baseURL string, c echo.Context) error {
	userID, _ := c.Get(middleware.UserIDContextKey).(string)
	if userID == "" {
		return utils.SendProblem(c, baseURL, 401, "unauthorized", "Token inválido ou expirado", "token de autenticação ausente, inválido ou expirado")
	}
	missing := func() error {
		return utils.SendProblem(c, baseURL, 404, "not-found", "Recurso não encontrado", "imagem não encontrada")
	}
	failure := func() error {
		return utils.SendProblem(c, baseURL, 500, "internal", "Erro interno", "falha ao buscar imagem")
	}
	id, pictureID := c.Param("embed_id"), c.Param("picture_id")
	if uuid.Validate(id) != nil || uuid.Validate(pictureID) != nil {
		return missing()
	}
	embed, err := services.GetEmbed(c.Request().Context(), id, userID)
	if errors.Is(err, services.ErrEmbedNotFound) || errors.Is(err, services.ErrChannelNotFound) {
		return missing()
	}
	if err != nil {
		return failure()
	}
	for _, picture := range embed.Pictures {
		if picture.ID != pictureID {
			continue
		}
		switch picture.MimeType {
		case "image/jpeg", "image/png", "image/webp", "image/gif":
		default:
			return missing()
		}
		file, err := os.Open(services.MediaBlobPath(picture.MediaSHA))
		if errors.Is(err, os.ErrNotExist) {
			return missing()
		}
		if err != nil {
			return failure()
		}
		defer file.Close()
		c.Response().Header().Set("Cache-Control", "private, no-store")
		c.Response().Header().Set("X-Content-Type-Options", "nosniff")
		return c.Stream(http.StatusOK, picture.MimeType, file)
	}
	return missing()
}
