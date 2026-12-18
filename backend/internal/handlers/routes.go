package handlers

import (
	"papo/internal/config"
	"papo/internal/middleware"

	"github.com/labstack/echo/v4"
)

// RegisterAuthRoutes registra as rotas de autenticação.
// Todas as rotas usam o mesmo rate limiter (token bucket por IP) para
// proteção contra abuso.
func RegisterAuthRoutes(e *echo.Echo, cfg *config.Config) {
	authRateLimit := middleware.RateLimit(cfg.AuthRateLimit, cfg.AuthRateBurst)

	e.POST("/auth/register", func(c echo.Context) error {
		return RegisterHandler(cfg.BaseURL, c)
	}, authRateLimit)
	e.POST("/auth/login", func(c echo.Context) error {
		return LoginHandler(cfg.BaseURL, c)
	}, authRateLimit)
	e.POST("/auth/login_server", func(c echo.Context) error {
		return LoginServerHandler(cfg.BaseURL, c)
	}, authRateLimit)
	e.POST("/auth/password_reset", func(c echo.Context) error {
		return ConsumePasswordResetHandler(cfg.BaseURL, c)
	}, authRateLimit)
	e.GET("/auth/whoami", func(c echo.Context) error {
		return WhoamiHandler(cfg.BaseURL, c)
	}, authRateLimit, middleware.JWTMiddleware)
	e.POST("/auth/logout", func(c echo.Context) error {
		return LogoutHandler(cfg.BaseURL, c)
	}, authRateLimit)
	e.POST("/auth/refresh", func(c echo.Context) error {
		return RefreshHandler(cfg.BaseURL, c)
	}, authRateLimit)
	e.GET("/auth/connected_devices", func(c echo.Context) error {
		return ConnectedDevicesHandler(cfg.BaseURL, c)
	}, authRateLimit, middleware.JWTMiddleware)
	e.POST("/auth/drop_connection", func(c echo.Context) error {
		return DropConnectionHandler(cfg.BaseURL, c)
	}, authRateLimit, middleware.JWTMiddleware)
}

// RegisterUserRoutes registra as rotas de usuários.
func RegisterUserRoutes(e *echo.Echo, cfg *config.Config) {
	// Avatar público (sem JWT): URL absoluta consumida por agentes externos
	// (bot bridge → Discord busca a URL para exibir o ícone do autor). Serve
	// somente avatares; mídia geral continua autenticada em /media/:sha_hash.
	e.GET("/users/:user_id/avatar", func(c echo.Context) error {
		return GetUserAvatarHandler(cfg.BaseURL, c)
	})
	e.GET("/users/blocks", func(c echo.Context) error {
		return ListUserBlocksHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.POST("/users/:user_id/block", func(c echo.Context) error {
		return BlockUserHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.DELETE("/users/:user_id/block", func(c echo.Context) error {
		return UnblockUserHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.GET("/users", func(c echo.Context) error {
		return ListUsersHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.GET("/users/:user_id/profile", func(c echo.Context) error {
		return ProfileHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.POST("/users/profile_batch", func(c echo.Context) error {
		return ProfileBatchHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.POST("/users/user_summary_batch", func(c echo.Context) error {
		return UserSummaryBatchHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.PUT("/users/settings", func(c echo.Context) error {
		return UpdateSettingsHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.PUT("/users/:user_id", func(c echo.Context) error {
		return UpdateUserHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.PUT("/users/:user_id/status", func(c echo.Context) error {
		return UpdateStatusHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.GET("/users/:user_id/notifications", func(c echo.Context) error {
		return ListUserNotificationsHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.PUT("/users/:user_id/read_notification", func(c echo.Context) error {
		return ReadNotificationHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.PUT("/users/:user_id/avatar", func(c echo.Context) error {
		return UpdateAvatarHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.PUT("/users/:user_id/banner", func(c echo.Context) error {
		return UpdateBannerHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.PUT("/users/:user_id/password", func(c echo.Context) error {
		return ChangePasswordHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	// Dispositivos de push do usuário autenticado (user_id do cookie, nunca do
	// cliente).
	e.PUT("/users/me/push-device", func(c echo.Context) error {
		return RegisterPushDeviceHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.DELETE("/users/me/push-device", func(c echo.Context) error {
		return RemovePushDeviceHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.GET("/users/:user_id/ban/preview", func(c echo.Context) error {
		return PreviewBanHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireServerOwnerOrManageServer())
	e.PUT("/users/:user_id/ban", func(c echo.Context) error {
		return BanUserHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireServerOwnerOrManageServer())
	// Reset de senha: o próprio usuário ou somente o dono do servidor
	// (manage_server não pode resetar senha de outras pessoas).
	e.POST("/users/:user_id/reset", func(c echo.Context) error {
		return ResetUserHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireSelfOrServerOwner())
}

// RegisterServerRoutes registra as rotas do servidor (1 backend = 1
// servidor).
func RegisterServerRoutes(e *echo.Echo, cfg *config.Config) {
	e.POST("/server", func(c echo.Context) error {
		return CreateServerHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.GET("/server", func(c echo.Context) error {
		return GetServerHandler(cfg.BaseURL, c)
	})
	e.PUT("/server", func(c echo.Context) error {
		return ReplaceServerHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireServerOwnerOrManageServer())
	e.PATCH("/server", func(c echo.Context) error {
		return PatchServerHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireServerOwnerOrManageServer())
}

// RegisterChannelRoutes registra as rotas de canais.
func RegisterChannelRoutes(e *echo.Echo, cfg *config.Config) {
	e.GET("/channels", func(c echo.Context) error {
		return ListChannelsHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.POST("/channels", func(c echo.Context) error {
		return CreateChannelHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageChannels())
	e.PUT("/channels/:channel_id", func(c echo.Context) error {
		return UpdateChannelHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageChannels())
	e.PUT("/channels/:channel_id/change_position", func(c echo.Context) error {
		return ChangeChannelPositionHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageChannels())
	e.DELETE("/channels/:channel_id", func(c echo.Context) error {
		return DeleteChannelHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageChannels())
	e.GET("/channels/:channel_id/pinned", func(c echo.Context) error {
		return ListPinnedMessagesHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.GET("/channels/:channel_id/permissions", func(c echo.Context) error {
		return GetChannelPermissionsHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.PUT("/channels/:channel_id/permissions/:role_id", func(c echo.Context) error {
		return UpdateChannelPermissionsHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageChannels())
	e.DELETE("/channels/:channel_id/role/:role_id", func(c echo.Context) error {
		return DeleteChannelRoleHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageChannels())
	e.POST("/channels/:channel_id/user/:user_id/settings", func(c echo.Context) error {
		return UpdateChannelUserSettingHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.PUT("/channels/read", func(c echo.Context) error {
		return MarkChannelsReadHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.PUT("/channels/:channel_id/read", func(c echo.Context) error {
		return MarkChannelReadHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
}

// RegisterDirectMessageRoutes registra as rotas de mensagens diretas.
func RegisterDirectMessageRoutes(e *echo.Echo, cfg *config.Config) {
	e.GET("/dms", func(c echo.Context) error {
		return ListDirectMessagesHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.POST("/dms", func(c echo.Context) error {
		return OpenDirectMessageHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.GET("/dms/:dm_id", func(c echo.Context) error {
		return GetDirectMessageHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.DELETE("/dms/:dm_id", func(c echo.Context) error {
		return HideDirectMessageHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
}

// RegisterMessageRoutes registra as rotas de mensagens.
func RegisterMessageRoutes(e *echo.Echo, cfg *config.Config) {
	e.GET("/channels/:channel_id/messages", func(c echo.Context) error {
		return ListMessagesHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	// POST /messages carrega attachments (multipart de até 100MB): limite de
	// upload próprio, dispensado do limite global JSON (ver main.go).
	e.POST("/messages", func(c echo.Context) error {
		return CreateMessageHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.BodyLimit(middleware.MaxUploadBodySize, nil))
	e.PUT("/messages/:message_id", func(c echo.Context) error {
		return UpdateMessageHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.DELETE("/messages/:message_id", func(c echo.Context) error {
		return DeleteMessageHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.POST("/channels/:channel_id/messages/:message_id/pin", func(c echo.Context) error {
		return PinMessageHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.DELETE("/channels/:channel_id/messages/:message_id/pin", func(c echo.Context) error {
		return UnpinMessageHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.POST("/channels/:channel_id/messages/:message_id/reactions", func(c echo.Context) error {
		return AddReactionHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.GET("/channels/:channel_id/messages/:message_id/reactions", func(c echo.Context) error {
		return ListReactionsHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.DELETE("/channels/:channel_id/messages/:message_id/reactions", func(c echo.Context) error {
		return RemoveReactionHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
}

// RegisterAttachmentRoutes registra as rotas de attachments.
func RegisterAttachmentRoutes(e *echo.Echo, cfg *config.Config) {
	e.GET("/attachments/:file_id", func(c echo.Context) error {
		return DownloadAttachmentHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.GET("/attachments/:file_id/thumbnail", func(c echo.Context) error {
		return DownloadAttachmentThumbnailHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
}

// RegisterMediaRoutes registra as rotas de mídia content-addressable.
func RegisterMediaRoutes(e *echo.Echo, cfg *config.Config) {
	e.GET("/media/:sha_hash", func(c echo.Context) error {
		return GetMediaHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
}

// RegisterEmbedRoutes registra as rotas de embeds.
func RegisterEmbedRoutes(e *echo.Echo, cfg *config.Config) {
	e.GET("/embeds/:embed_id", func(c echo.Context) error {
		return GetEmbedHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.GET("/embeds/:embed_id/pictures/:picture_id", func(c echo.Context) error {
		return GetEmbedPictureHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.GET("/embeds/:embed_id/video", func(c echo.Context) error {
		return GetEmbedVideoHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
}

// RegisterEmojiRoutes registra as rotas de emojis.
func RegisterEmojiRoutes(e *echo.Echo, cfg *config.Config) {
	e.GET("/emojis", func(c echo.Context) error {
		return ListEmojisHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.POST("/emojis", func(c echo.Context) error {
		return CreateEmojiHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageServer())
	e.DELETE("/emojis/:emoji_id", func(c echo.Context) error {
		return DeleteEmojiHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
}

// RegisterRoleRoutes registra as rotas de roles e de atribuição de roles a usuários.
func RegisterRoleRoutes(e *echo.Echo, cfg *config.Config) {
	e.GET("/roles", func(c echo.Context) error {
		return ListRolesHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
	e.POST("/roles", func(c echo.Context) error {
		return CreateRoleHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageRoles())
	e.PUT("/roles/:role_id", func(c echo.Context) error {
		return UpdateRoleHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageRoles())
	e.DELETE("/roles/:role_id", func(c echo.Context) error {
		return DeleteRoleHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageRoles())
	e.POST("/users/:user_id/roles", func(c echo.Context) error {
		return AssignUserRoleHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageRoles())
	e.DELETE("/users/:user_id/roles/:role_id", func(c echo.Context) error {
		return RemoveUserRoleHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageRoles())
}

// RegisterSearchRoutes registra as rotas de busca.
func RegisterSearchRoutes(e *echo.Echo, cfg *config.Config) {
	e.POST("/search", func(c echo.Context) error {
		return SearchHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
}

// RegisterAdminRoutes registra as rotas administrativas.
func RegisterAdminRoutes(e *echo.Echo, cfg *config.Config) {
	e.GET("/admin/audit-logs", func(c echo.Context) error {
		return ListAuditLogsHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageServer())
}

// RegisterVoiceRoutes registra as rotas de voz/câmera (SFU embutido).
func RegisterVoiceRoutes(e *echo.Echo, cfg *config.Config) {
	e.GET("/voice/ice-servers", func(c echo.Context) error {
		return ICEServersHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
}

// RegisterWebSocketRoutes registra a rota do WebSocket.
// Usa o mesmo cookie Auth da API REST: o JWT é validado pelo
// JWTMiddleware durante o handshake, antes do upgrade da conexão.
func RegisterWebSocketRoutes(e *echo.Echo, cfg *config.Config) {
	e.GET("/ws", func(c echo.Context) error {
		return WebSocketHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware)
}

// RegisterWebhookRoutes registra a gestão (JWT + manage_webhooks) e a execução
// (Bearer do token escopado do webhook) dos webhooks. A execução não aceita
// cookie de sessão nem JWT: a única credencial é o token do webhook. O upload
// usa o mesmo limite de corpo de POST /messages (110MB), dispensando o limite
// global de JSON (ver o skip em main.go).
func RegisterWebhookRoutes(e *echo.Echo, cfg *config.Config) {
	e.POST("/webhooks", func(c echo.Context) error {
		return CreateWebhookHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageWebhooks())
	e.GET("/webhooks", func(c echo.Context) error {
		return ListWebhooksHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageWebhooks())
	e.PATCH("/webhooks/:webhook_id", func(c echo.Context) error {
		return UpdateWebhookHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageWebhooks())
	e.DELETE("/webhooks/:webhook_id", func(c echo.Context) error {
		return DeleteWebhookHandler(cfg.BaseURL, c)
	}, middleware.JWTMiddleware, middleware.RequireManageWebhooks())
	// Avatar público do webhook (mesma regra do avatar de usuário): consumidores
	// externos buscam a imagem sem cookie de sessão.
	e.GET("/webhooks/:webhook_id/avatar", func(c echo.Context) error {
		return GetWebhookAvatarHandler(cfg.BaseURL, c)
	})
	e.POST("/webhooks/:webhook_id/messages", func(c echo.Context) error {
		return ExecuteWebhookHandler(cfg.BaseURL, c)
	}, middleware.BodyLimit(middleware.MaxUploadBodySize, nil))
	e.PUT("/webhooks/:webhook_id/messages/:message_id", func(c echo.Context) error {
		return EditWebhookMessageHandler(cfg.BaseURL, c)
	})
	e.DELETE("/webhooks/:webhook_id/messages/:message_id", func(c echo.Context) error {
		return DeleteWebhookMessageHandler(cfg.BaseURL, c)
	})
}
