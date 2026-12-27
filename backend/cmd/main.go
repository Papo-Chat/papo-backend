package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"time"

	"papo/internal/config"
	"papo/internal/handlers"
	"papo/internal/middleware"
	"papo/internal/moderation"
	"papo/internal/push"
	"papo/internal/services"
	"papo/internal/storage"
	"papo/internal/utils"
	"papo/internal/webrtc"
	"papo/internal/websocket"

	"github.com/labstack/echo/v4"
	echoMiddleware "github.com/labstack/echo/v4/middleware"
)

// minJWTSecretLength é o tamanho mínimo (em bytes) do segredo HMAC-SHA256
// (256 bits, recomendação OWASP/NIST para HS256).
const minJWTSecretLength = 32

// validateJWTSecret valida o segredo usado para assinar/validar os tokens
// HS256. O servidor não deve iniciar sem uma chave válida.
func validateJWTSecret(secret string) error {
	if secret == "" {
		return errors.New("JWT_SECRET ausente: defina a variável de ambiente JWT_SECRET para iniciar o servidor")
	}
	if len(secret) < minJWTSecretLength {
		return fmt.Errorf("JWT_SECRET muito curto: use pelo menos %d caracteres", minJWTSecretLength)
	}
	return nil
}

// validateTurnSecret valida o segredo HMAC do TURN (obrigatório e com ≥ 32
// bytes quando TURN_URLS está configurado — credencial efêmera RFC 5389).
func validateTurnSecret(cfg *config.Config) error {
	if len(cfg.TURNURLs) == 0 {
		return nil
	}
	if cfg.TURNSecret == "" {
		return errors.New("TURN_SECRET ausente: defina a variável de ambiente TURN_SECRET para usar TURN")
	}
	if len(cfg.TURNSecret) < minJWTSecretLength {
		return fmt.Errorf("TURN_SECRET muito curto: use pelo menos %d caracteres", minJWTSecretLength)
	}
	return nil
}

// validatePublicURL valida PUBLIC_URL quando definida: um endereço inválido
// faria o push levar um endereço que o app não reconhece.
func validatePublicURL(cfg *config.Config) error {
	_, err := config.NormalizePublicURL(cfg.PublicURL)
	return err
}

func main() {
	cfg := config.LoadConfig()

	if err := validateJWTSecret(cfg.JWTSecret); err != nil {
		utils.Fatal(err.Error())
	}
	if err := validateTurnSecret(cfg); err != nil {
		utils.Fatal(err.Error())
	}
	if err := validatePublicURL(cfg); err != nil {
		utils.Fatal(err.Error())
	}

	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	// Inicializa a conexão com PostgreSQL
	if err := storage.InitDB(cfg.DatabaseURL); err != nil {
		utils.Fatal("Falha ao iniciar conexão com PostgreSQL: " + err.Error())
	}
	defer storage.CloseDB()

	// Inicia o hub WebSocket (estado efêmero de transporte).
	hub := websocket.GetHub()
	go hub.Run()

	// SFU de voz (estado efêmero em memória): o Signaler envia os eventos de
	// voz via hub e a audiência usa a permissão connect_voice (fail-closed).
	voiceMgr := webrtc.NewManager(cfg, webrtc.Signaler{
		SendToUser:       hub.SendToUser,
		SendToClient:     hub.SendToClient,
		ClientAnswers:    hub.ClientAnswers,
		BroadcastToUsers: func(allowed map[string]bool, event any) { hub.BroadcastToUsers(event, allowed) },
		VoiceAudience: func(channelID string) (map[string]bool, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			allowed, err := services.VoiceConnectors(ctx, channelID, hub.OnlineUserIDs())
			if errors.Is(err, services.ErrChannelNotFound) || errors.Is(err, services.ErrInvalidChannelType) {
				return nil, nil
			}
			return allowed, err
		},
	})
	// Última conexão do usuário caiu: remove o peer das salas de voz.
	hub.SetOnClientOffline(voiceMgr.ClientOffline)
	hub.SetOnUserOffline(voiceMgr.UserOffline)

	// Rotina de manutenção (GC de mídia + purge de auditoria): roda no boot e
	// a cada 12h. O cancelamento do ctx para o scheduler e interrompe o job em
	// curso (a trigger append-only de audit_logs é recriada mesmo assim).
	maintenanceCtx, stopMaintenance := context.WithCancel(context.Background())
	defer stopMaintenance()
	go services.RunMaintenance(maintenanceCtx, cfg)

	// Moderação assíncrona de imagens (nudez/gore): fila limitada + worker
	// Python supervisionado por este processo (no-op quando
	// MODERATION_ENABLED=false); nunca bloqueia o envio de mensagem.
	moderationCtx, stopModeration := context.WithCancel(context.Background())
	defer stopModeration()
	moderation.Init(cfg, moderationCtx)

	// Push: quando habilitado (USE_FCM_RELAY=true), o backend supervisiona o
	// papo-push via os/exec (no-op quando desabilitado). O worker é o único
	// responsável pela entrega; falha de push nunca derruba o servidor.
	pushCtx, stopPush := context.WithCancel(context.Background())
	defer stopPush()
	push.Init(cfg, pushCtx)

	e := echo.New()

	// IP do cliente (echo.Echo.IPExtractor): o fallback legacy do Echo confia
	// em X-Forwarded-For/X-Real-IP sem validação de proxy confiável (spoofing
	// de IP), então o extractor é sempre explícito.
	var cfIPs *utils.CloudflareIPs
	if cfg.CloudflareProxy && len(cfg.TrustedProxyCIDRs) > 0 {
		utils.Fatal("CLOUDFLARE_PROXY e TRUSTED_PROXY_CIDRS são mutuamente exclusivos")
	}
	if cfg.CloudflareProxy {
		// Lista de IPs do Cloudflare: busca no boot e a cada 12h via API
		// (falha mantém a última lista válida; no boot, o fallback hardcoded).
		cfIPs = utils.NewCloudflareIPs()
		cfCtx, stopCF := context.WithCancel(context.Background())
		defer stopCF()
		go cfIPs.Run(cfCtx)

		// IP real = header CF-Connecting-IP (confiável porque o middleware
		// abaixo só deixa passar conexões vindas de IPs do Cloudflare).
		e.IPExtractor = middleware.CloudflareIPExtractor(cfIPs)
	} else if len(cfg.TrustedProxyCIDRs) > 0 {
		// Reverse proxy conhecido (por exemplo nginx local): X-Real-IP só é
		// aceito quando o peer direto pertence a uma CIDR explicitamente
		// confiável. Clientes externos continuam sem poder forjar o IP.
		extractor, err := middleware.TrustedProxyIPExtractor(cfg.TrustedProxyCIDRs)
		if err != nil {
			utils.Fatal("TRUSTED_PROXY_CIDRS inválido: " + err.Error())
		}
		e.IPExtractor = extractor
	} else {
		// Sem proxy: IP da conexão direta (nunca de headers).
		e.IPExtractor = middleware.DirectIPExtractor
	}

	// CORS antes dos demais middlewares: os preflights OPTIONS recebem os
	// cabeçalhos CORS mesmo quando as demais rotas respondem erro.
	e.Use(middleware.CORS(cfg.CORSOrigins))
	e.Use(echoMiddleware.RequestLogger())
	e.Use(echoMiddleware.Recover())
	e.Use(echoMiddleware.RequestID())
	e.Use(middleware.RequestIDMiddleware)
	// CLOUDFLARE_PROXY: barra conexões que não vêm de um IP do Cloudflare e
	// exige o header CF-Connecting-IP (IP real do cliente). Antes de
	// AuditContext/RateLimit, que usam o IP real.
	if cfIPs != nil {
		e.Use(middleware.CloudflareProxy(cfIPs))
	}
	// Injeta IP real e User-Agent no request context para a auditoria (a
	// camada de service só recebe o request context, sem o echo.Context).
	e.Use(middleware.AuditContext)
	// Rate limit global por IP em todos os endpoints (inclui o handshake
	// WebSocket em GET /ws). As rotas de auth mantêm um limite próprio mais
	// restrito, aplicado por cima deste.
	e.Use(middleware.RateLimit(cfg.RateLimit, cfg.RateBurst))
	// Limite global de corpo (4MB JSON). POST /messages e o upload de webhook
	// (POST /webhooks/:webhook_id/messages) são dispensados aqui e usam o
	// próprio limite de upload (110MB) registrado na rota.
	e.Use(middleware.BodyLimit(middleware.MaxJSONBodySize, func(c echo.Context) bool {
		return c.Path() == "/messages" || c.Path() == "/webhooks/:webhook_id/messages"
	}))

	e.GET("/health", handlers.HealthHandler)
	handlers.RegisterAuthRoutes(e, cfg)
	handlers.RegisterUserRoutes(e, cfg)
	handlers.RegisterServerRoutes(e, cfg)
	handlers.RegisterChannelRoutes(e, cfg)
	handlers.RegisterVoiceRoutes(e, cfg)
	handlers.RegisterDirectMessageRoutes(e, cfg)
	handlers.RegisterMessageRoutes(e, cfg)
	handlers.RegisterWebhookRoutes(e, cfg)
	handlers.RegisterAttachmentRoutes(e, cfg)
	handlers.RegisterMediaRoutes(e, cfg)
	handlers.RegisterEmbedRoutes(e, cfg)
	handlers.RegisterEmojiRoutes(e, cfg)
	handlers.RegisterRoleRoutes(e, cfg)
	handlers.RegisterSearchRoutes(e, cfg)
	handlers.RegisterAdminRoutes(e, cfg)
	handlers.RegisterWebSocketRoutes(e, cfg)

	addr := fmt.Sprintf(":%s", cfg.ServerPort)
	go func() {
		if err := e.Start(addr); err != nil {
			utils.Fatal("Falha ao iniciar o servidor: " + err.Error())
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt)
	<-quit

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := e.Shutdown(ctx); err != nil {
		utils.Fatal("Falha ao desligar o servidor: " + err.Error())
	}

	// Encerra a moderação de imagens (workers da fila + processo Python).
	moderation.Shutdown()

	// Encerra o supervisor do push (o papo-push recebe SIGTERM e encerra os
	// jobs em andamento de forma limpa quando possível).
	push.Shutdown()

	// Encerra as conexões WebSocket ativas (close frame) e para o Hub.
	hub.Shutdown()

	// Encerra o SFU de voz (fecha as PeerConnections) após o hub (os eventos
	// de saída de sala precisam do hub ativo para ser entregues).
	voiceMgr.Shutdown()

	utils.Info("Servidor desligado")
}
