package services

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"papo/internal/config"
	"papo/internal/models"
	"papo/internal/storage"
	"papo/internal/utils"
)

// ErrMessageNotFound indica que a mensagem não existe.
var ErrMessageNotFound = errors.New("mensagem não encontrada")

// ErrPermissionDenied indica que o usuário autenticado não tem permissão
// para a operação.
var ErrPermissionDenied = errors.New("permissão negada")

// ErrTooManyAttachments indica que a mensagem excede o limite de attachments
// por mensagem (10, README).
var ErrTooManyAttachments = errors.New("máximo de attachments por mensagem excedido")

var ErrTooManyEmbeds = errors.New("máximo de embeds por mensagem excedido")

// ErrSpoilerOnEmbedAttachment indica um attachment marcado como spoiler (por
// spoiler_attachments) que a mensagem usa como mídia de embed.
var ErrSpoilerOnEmbedAttachment = errors.New("attachment usado em embed marcado como spoiler")

// ErrTooManyPinnedMessages indica que o canal atingiu o limite de mensagens
// pinadas (100, README).
var ErrTooManyPinnedMessages = errors.New("limite de mensagens pinadas por canal atingido")

// ErrMessageNotPinned indica que a mensagem não está pinada no canal
// (DELETE /channels/:channel_id/messages/:message_id/pin).
var ErrMessageNotPinned = errors.New("mensagem não está pinada")

// maxMessageContentLength é o tamanho máximo do content de uma mensagem
// (8192 caracteres, README).
const maxMessageContentLength = 8192

// maxAttachmentsPerMessage é o limite de attachments por mensagem (10,
// README).
const maxAttachmentsPerMessage = 10

// MaxMessageListLimit é o teto de mensagens por requisição de listagem
// (README: limite de 100 por requisição).
const MaxMessageListLimit = 100

// defaultMessageListLimit é o tamanho de página quando o cliente não envia
// o parâmetro de query limit.
const defaultMessageListLimit = 30

// ListMessages lista as mensagens de um canal com seus attachments, em ordem
// decrescente de criação (README: GET /channels/:channel_id/messages).
// Se since for fornecido, retorna apenas mensagens criadas após esse
// timestamp (polling de novas mensagens); se lastID for fornecido junto, o
// cursor é o par (created_at, id) e mensagens do mesmo timestamp com id
// menor que lastID também são incluídas (evita pular mensagens com timestamp
// igual).
// O dono do servidor do canal sempre pode ler; em canais sem roles com
// permissões definidas a leitura é livre para todos; nos demais, o usuário
// precisa da permissão read_channel em ao menos uma das roles do servidor.
// Retorna ErrChannelNotFound quando o canal não existe e
// ErrPermissionDenied quando o usuário não pode ler o canal.
// limit <= 0 usa defaultMessageListLimit; acima de MaxMessageListLimit o
// tamanho é reduzido ao teto.
func ListMessages(ctx context.Context, channelID, userID string, since *time.Time, lastID string) (models.MessageList, error) {
	return ListMessagesOrdered(ctx, channelID, userID, since, lastID, "desc", 0)
}

func ListMessagesOrdered(ctx context.Context, channelID, userID string, since *time.Time, lastID, order string, limit int) (models.MessageList, error) {
	if limit <= 0 {
		limit = defaultMessageListLimit
	}
	if limit > MaxMessageListLimit {
		limit = MaxMessageListLimit
	}

	orderAsc := false
	switch order {
	case "", "desc":
	case "asc":
		orderAsc = true
	default:
		return models.MessageList{}, ErrInvalidInput
	}
	if channelID == "" {
		return models.MessageList{}, ErrChannelNotFound
	}

	channel, err := storage.GetChannelByID(ctx, channelID)
	if errors.Is(err, storage.ErrNotFound) {
		return models.MessageList{}, ErrChannelNotFound
	}
	if err != nil {
		return models.MessageList{}, err
	}

	allowed, err := userHasChannelPermission(ctx, channel, userID, true, func(p models.ChannelPermission) bool {
		return p.ReadChannel
	})
	if err != nil {
		return models.MessageList{}, err
	}
	if !allowed {
		return models.MessageList{}, ErrPermissionDenied
	}

	messages, err := storage.ListMessagesWithAttachmentsByChannelOrdered(ctx, channelID, since, lastID, orderAsc, limit)
	if err != nil {
		return models.MessageList{}, err
	}

	hasMore := len(messages) > limit
	if hasMore {
		messages = messages[:limit]
	}

	messageIDs := make([]string, 0, len(messages))
	attachmentIDs := make([]string, 0)
	for _, m := range messages {
		messageIDs = append(messageIDs, m.ID)
		for _, a := range m.Attachments {
			attachmentIDs = append(attachmentIDs, a.ID)
		}
	}

	embedsByMessage, err := storage.ListEmbedsByMessageIDs(ctx, messageIDs)
	if err != nil {
		return models.MessageList{}, err
	}
	thumbnails, err := storage.ListThumbnailsByAttachmentIDs(ctx, attachmentIDs)
	if err != nil {
		return models.MessageList{}, err
	}
	reactionCounts, err := storage.ReactionCountsByMessages(ctx, messageIDs)
	if err != nil {
		return models.MessageList{}, err
	}
	userReactions, err := storage.UserReactionsByMessages(ctx, messageIDs, userID)
	if err != nil {
		return models.MessageList{}, err
	}
	for i := range messages {
		messages[i].Embeds = embedsByMessage[messages[i].ID]
		messages[i].Reactions = reactionCounts[messages[i].ID]
		messages[i].UserReactions = userReactions[messages[i].ID]
		setAttachmentThumbnails(&messages[i].Attachments, thumbnails)
	}

	// Listar mensagens NÃO avança o last_read do usuário: listar é leitura de
	// dados, não confirmação de leitura (abrir o canal com não lidas, paginar
	// histórico ou saltar para uma mensagem não devem marcar nada como lido).
	// O read é registrado explicitamente por PUT /channels/:channel_id/read
	// (services.MarkChannelRead), chamado pelo frontend quando o usuário
	// alcança a mensagem mais nova do canal.

	return models.MessageList{ChannelID: channelID, Messages: messages, HasMore: hasMore}, nil
}

// setAttachmentThumbnails popula o ThumbnailID e a geometria da thumbnail dos
// attachments a partir do mapa (vazio/ausente → ThumbnailID e dimensões nil).
// As dimensões só são expostas quando o registro tem largura e altura
// válidas (> 0): o frontend usa esses valores para reservar o box da mídia.
func setAttachmentThumbnails(attachments *[]models.MessageAttachment, thumbnails map[string]models.AttachmentThumbnail) {
	for i := range *attachments {
		thumb, ok := thumbnails[(*attachments)[i].ID]
		if !ok {
			continue
		}
		id := thumb.ID
		(*attachments)[i].ThumbnailID = &id
		if thumb.Width > 0 && thumb.Height > 0 {
			width, height := thumb.Width, thumb.Height
			(*attachments)[i].ThumbnailWidth = &width
			(*attachments)[i].ThumbnailHeight = &height
		}
	}
}

// CreateMessage cria uma nova mensagem em um canal (README: POST /messages),
// com attachments opcionais enviados no mesmo multipart.
// O content é opcional (a mensagem pode ter apenas attachments), mas a
// mensagem precisa de content ou de pelo menos um attachment; content vazio
// é gravado como NULL.
// O usuário precisa da permissão send_messages do canal (o dono do servidor
// do canal sempre pode e em canais sem roles definidas o envio é livre); se
// a mensagem tiver attachments, o usuário também precisa da permissão
// send_attachment em uma das roles do servidor.
//
// A gravação com attachment acontece em 3 etapas, não atômicas entre si:
//  1. grava o registro de attachment no banco (com o sha_hash do conteúdo);
//  2. grava o blob no storage, apenas se o sha_hash não estiver duplicado;
//  3. grava o registro de mensagem e vincula os attachments.
//
// Se uma etapa falhar, os registros órfãos são limpos pela rotina de
// manutenção (cron).
//
// O nome de cada attachment é sanitizado e o MIME type é detectado a partir
// do conteúdo (o header de content type do upload não é confiado); o
// tamanho é calculado dos bytes gravados.
//
// Os link embeds do content NÃO são processados aqui: o crawl bloquearia a
// resposta. Eles são processados em background (ProcessMessageEmbeds, chamado
// por uma goroutine no handler) e chegam via WS message_embeds_update. A
// resposta retorna apenas os embeds customizados criados (link embeds nil).
//
// embeds são os embeds customizados da mensagem (source_type='custom'):
// validados antes de qualquer gravação e com a mídia resolvida por download
// síncrono (o cliente informa a URL HTTPS e o backend baixa e re-serva).
//
// replyTo é opcional: quando informado, a mensagem referenciada deve existir
// e estar no MESMO canal (a referência pode virar apontador pendente depois,
// se a mensagem referenciada for excluída).
//
// Retorna ErrInvalidInput quando channel_id ou author_id estão ausentes,
// quando content excede 8192 caracteres, quando a mensagem não tem content
// nem attachments, quando um attachment tem nome inválido ou quando replyTo
// referencia uma mensagem de outro canal,
// ErrTooManyAttachments quando a mensagem tem mais de 10 attachments,
// ErrInvalidEmbed quando um embed customizado viola os limites de embed,
// ErrSpoilerOnEmbedAttachment quando um attachment marcado como spoiler é
// mídia de embed,
// ErrChannelNotFound quando o canal não existe,
// ErrMessageNotFound quando replyTo referencia uma mensagem inexistente,
// ErrPermissionDenied quando o autor não pode enviar mensagens no canal ou
// enviar attachments no servidor e ErrAttachmentTooLarge quando um arquivo
// excede 100MB.
func CreateMessage(ctx context.Context, channelID, authorID, content, replyTo string, attachments []AttachmentInput, embeds []EmbedInput) (models.MessageWithAttachment, error) {
	return CreateMessageWithOptions(ctx, channelID, authorID, content, replyTo, nil, attachments, embeds)
}

// CreateMessageWithOptions permite responder sem notificar o autor de replyTo.
// Sem notifyReply vale a preferência do autor. Menções explícitas continuam valendo.
func CreateMessageWithOptions(ctx context.Context, channelID, authorID, content, replyTo string, notifyReply *bool, attachments []AttachmentInput, embeds []EmbedInput) (models.MessageWithAttachment, error) {
	message, _, err := createMessageAs(ctx, channelID, authorID, "", nil, "", content, replyTo, notifyReply, attachments, embeds)
	return message, err
}

// CreateWebhookMessage envia uma mensagem usando a credencial escopada de um
// webhook: mesma validação, persistência e machinery de attachments/embeds das
// mensagens humanas. A autoridade é o token do webhook (já autenticado pelo
// handler), não um usuário.
//
// external é a autoria de exibição temporária da mensagem (nil usa a
// identidade persistente do webhook — ver resolveWebhookAuthor). sourceID é a
// chave de idempotência opcional (external_message_id): quando informada, um
// retry do mesmo webhook com a mesma chave devolve a mensagem existente sem
// duplicar (created = false); sem chave, cada envio cria uma mensagem nova.
//
// Retorna ErrInvalidExternalAuthor quando a autoria externa viola as regras,
// ErrInvalidInput quando sourceID excede 200 caracteres ou content é longo
// demais, e os mesmos erros de CreateMessage para canal/reply/attachments.
func CreateWebhookMessage(ctx context.Context, w models.Webhook, external *models.ExternalAuthor, sourceID, content, replyTo string, attachments []AttachmentInput, embeds []EmbedInput) (models.MessageWithAttachment, bool, error) {
	return CreateWebhookMessageWithOptions(ctx, w, external, sourceID, content, replyTo, nil, attachments, embeds)
}

// CreateWebhookMessageWithOptions aplica a mesma opção de resposta ao webhook.
// Um retry mantém a escolha do primeiro envio.
func CreateWebhookMessageWithOptions(ctx context.Context, w models.Webhook, external *models.ExternalAuthor, sourceID, content, replyTo string, notifyReply *bool, attachments []AttachmentInput, embeds []EmbedInput) (models.MessageWithAttachment, bool, error) {
	if err := validateExternalAuthor(external); err != nil {
		return models.MessageWithAttachment{}, false, err
	}
	if len(sourceID) > 200 {
		return models.MessageWithAttachment{}, false, ErrInvalidInput
	}
	external = resolveWebhookAuthor(w, external)
	return createMessageAs(ctx, w.ChannelID, "", w.ID, external, sourceID, content, replyTo, notifyReply, attachments, embeds)
}

// createMessageAs é o INSERT comum de mensagens humanas e de webhook. Para
// webhook com sourceID, a chave única parcial (webhook_id, external_message_id)
// torna o POST seguro a retry: a leitura antecipada devolve a mensagem
// existente e o ON CONFLICT cobre a corrida entre dois retries simultâneos
// (os attachments do retry perdedor ficam órfãos e são limpos pela manutenção).
func createMessageAs(ctx context.Context, channelID, authorID, webhookID string, external *models.ExternalAuthor, sourceID, content, replyTo string, notifyReply *bool, attachments []AttachmentInput, embeds []EmbedInput) (models.MessageWithAttachment, bool, error) {
	if webhookID == "" && authorID == "" {
		return models.MessageWithAttachment{}, false, ErrInvalidInput
	}
	if webhookID != "" && sourceID != "" {
		if existing, err := storage.GetWebhookMessage(ctx, webhookID, sourceID); err == nil {
			// Retry do mesmo envio: devolve a mensagem existente completa
			// (attachments e embeds inclusos) sem regravar nada.
			full, err := messageWithRelations(ctx, existing)
			return full, false, err
		} else if !errors.Is(err, storage.ErrNotFound) {
			return models.MessageWithAttachment{}, false, err
		}
	}

	if channelID == "" {
		return models.MessageWithAttachment{}, false, ErrChannelNotFound
	}
	if utf8.RuneCountInString(content) > maxMessageContentLength {
		return models.MessageWithAttachment{}, false, ErrInvalidInput
	}
	if content == "" && len(attachments) == 0 && len(embeds) == 0 {
		return models.MessageWithAttachment{}, false, ErrInvalidInput
	}
	if len(attachments) > maxAttachmentsPerMessage {
		return models.MessageWithAttachment{}, false, ErrTooManyAttachments
	}
	if len(embeds) > maxEmbedsPerMessage {
		return models.MessageWithAttachment{}, false, ErrTooManyEmbeds
	}

	for _, att := range attachments {
		fileName := utils.SanitizeFileName(att.OriginalFileName)
		if fileName == "" || utf8.RuneCountInString(fileName) > maxAttachmentNameLength {
			return models.MessageWithAttachment{}, false, ErrInvalidInput
		}
	}
	// Embeds e referências a attachments são validados antes de qualquer gravação.
	if err := validateCustomEmbeds(embeds); err != nil {
		return models.MessageWithAttachment{}, false, err
	}
	if err := validateEmbedAttachmentReferences(embeds, attachments); err != nil {
		return models.MessageWithAttachment{}, false, err
	}
	if err := validateSpoilerAttachments(embeds, attachments); err != nil {
		return models.MessageWithAttachment{}, false, err
	}

	channel, err := storage.GetChannelByID(ctx, channelID)
	if errors.Is(err, storage.ErrNotFound) {
		return models.MessageWithAttachment{}, false, ErrChannelNotFound
	}
	if err != nil {
		return models.MessageWithAttachment{}, false, err
	}
	if channel.Type != "text" && channel.Type != "voice" && channel.Type != "dm" {
		return models.MessageWithAttachment{}, false, ErrPermissionDenied
	}
	// Webhooks não existem em DMs (a criação já restringe a canais text/voice;
	// a checagem aqui protege contra inconsistência de dados).
	if webhookID != "" && channel.Type == "dm" {
		return models.MessageWithAttachment{}, false, ErrPermissionDenied
	}
	if channel.Type == "dm" {
		member, blocked, err := storage.DirectConversationAccess(ctx, channel.ID, authorID)
		if errors.Is(err, storage.ErrNotFound) || !member {
			return models.MessageWithAttachment{}, false, ErrPermissionDenied
		}
		if err != nil {
			return models.MessageWithAttachment{}, false, err
		}
		if blocked {
			return models.MessageWithAttachment{}, false, ErrDirectMessageBlocked
		}
	}

	// A permissão send_messages é uma regra de usuário: o webhook já carregou
	// a própria autorização (token escopado ao canal) no handler.
	allowed := true
	if webhookID == "" {
		allowed, err = userHasChannelPermission(ctx, channel, authorID, true, func(p models.ChannelPermission) bool {
			return p.SendMessages
		})
	}
	if err != nil {
		return models.MessageWithAttachment{}, false, err
	}
	if !allowed {
		return models.MessageWithAttachment{}, false, ErrPermissionDenied
	}

	// send_attachment é uma regra de usuário; attachments de webhook pertencem
	// ao criador da credencial (gestão), não a um remetente humano.
	if len(attachments) > 0 && channel.Type != "dm" && webhookID == "" {
		allowed, err := userHasRolePermission(ctx, authorID, func(p models.RolePermissions) bool {
			return p.SendAttachment
		})
		if err != nil {
			return models.MessageWithAttachment{}, false, err
		}
		if !allowed {
			return models.MessageWithAttachment{}, false, ErrPermissionDenied
		}
	}

	// Valida o reply_to (se informado): a mensagem referenciada deve existir
	// e estar no mesmo canal.
	if replyTo != "" {
		referenced, err := storage.GetMessageByID(ctx, replyTo)
		if errors.Is(err, storage.ErrNotFound) {
			return models.MessageWithAttachment{}, false, ErrMessageNotFound
		}
		if err != nil {
			return models.MessageWithAttachment{}, false, err
		}
		if referenced.ChannelID != channelID {
			return models.MessageWithAttachment{}, false, ErrInvalidInput
		}
	}

	// Mídia de webhook (attachments e embeds customizados) é propriedade do
	// criador humano da credencial: ele responde pela referência media.
	mediaOwner := authorID
	if webhookID != "" {
		hook, _, err := storage.GetActiveWebhookWithHash(ctx, webhookID)
		if err != nil {
			return models.MessageWithAttachment{}, false, ErrPermissionDenied
		}
		mediaOwner = hook.CreatedBy
	}

	createdAttachments := make([]models.Attachments, 0, len(attachments))
	messageAttachmentsStored := make([]models.Attachments, 0, len(attachments))
	messageAttachmentIDs := make([]string, 0, len(attachments))
	embedOnlyNames := embedAttachmentNames(embeds)
	for _, att := range attachments {
		// Convenção do Discord: arquivo com nome começando por SPOILER_ é
		// spoiler, com ou sem spoiler_attachments. O nome não muda.
		att.Spoiler = att.Spoiler || hasSpoilerFileNamePrefix(att.OriginalFileName)
		created, err := storeAttachment(ctx, att, mediaOwner)
		if err != nil {
			return models.MessageWithAttachment{}, false, err
		}
		createdAttachments = append(createdAttachments, created)
		if embedOnlyNames[created.OriginalFileName] {
			continue
		}
		messageAttachmentsStored = append(messageAttachmentsStored, created)
		messageAttachmentIDs = append(messageAttachmentIDs, created.ID)
	}

	message, inserted, err := storage.CreateMessageAs(
		ctx, channelID, authorID, webhookID, external, sourceID, content, replyTo, notifyReply, messageAttachmentIDs,
	)
	if err != nil {
		return models.MessageWithAttachment{}, false, err
	}
	if !inserted {
		// Corrida entre retries: outro request inseriu primeiro. Devolve a
		// mensagem existente completa; os attachments deste retry ficam órfãos
		// (messages_id NULL) e são removidos pela manutenção periódica.
		full, err := messageWithRelations(ctx, message)
		return full, false, err
	}

	if channel.Type == "dm" {
		if err := storage.ShowDirectConversationForMembers(ctx, channelID); err != nil {
			// A mensagem já foi persistida. Não transforme uma falha auxiliar de
			// visibilidade da rail em 500, pois o cliente poderia repetir o envio.
			utils.Errorf("falha ao reabrir DM %s após mensagem %s: %v", channelID, message.ID, err)
		}
	}

	messageAttachments := toMessageAttachments(messageAttachmentsStored)
	if len(messageAttachmentIDs) > 0 {
		thumbnails, err := storage.ListThumbnailsByAttachmentIDs(ctx, messageAttachmentIDs)
		if err != nil {
			return models.MessageWithAttachment{}, false, err
		}
		setAttachmentThumbnails(&messageAttachments, thumbnails)
	}

	messageEmbeds, err := CreateCustomEmbedsWithAttachments(ctx, mediaOwner, embeds, createdAttachments)
	if err != nil {
		return models.MessageWithAttachment{}, false, err
	}
	if len(messageEmbeds) > 0 {
		embedIDs := make([]string, 0, len(messageEmbeds))
		for _, e := range messageEmbeds {
			embedIDs = append(embedIDs, e.ID)
		}
		if err := storage.AddMessageEmbeds(ctx, message.ID, embedIDs); err != nil {
			utils.Errorf("falha ao vincular embeds à mensagem %s: %v", message.ID, err)
			return models.MessageWithAttachment{}, false, err
		}
	}

	if webhookID == "" {
		RecordAudit(ctx, AuditEntry{
			ActorID:    authorID,
			Action:     ActionMessageCreate,
			EntityType: EntityMessage,
			EntityID:   &message.ID,
			Metadata:   map[string]any{"channel_id": channelID},
		})
		for _, att := range createdAttachments {
			RecordAudit(ctx, AuditEntry{
				ActorID:    authorID,
				Action:     ActionMediaUpload,
				EntityType: EntityAttachment,
				EntityID:   &att.ID,
				Metadata: map[string]any{
					"filename":  att.OriginalFileName,
					"mime_type": att.MimeType,
				},
			})
		}
	} else {
		// Ação de máquina, nunca do criador da credencial: actor_id NULL e
		// metadata vinculam o evento ao webhook autenticado.
		RecordAudit(ctx, AuditEntry{
			Action:     ActionMessageCreate,
			EntityType: EntityMessage,
			EntityID:   &message.ID,
			Metadata:   map[string]any{"channel_id": channelID, "webhook_id": webhookID},
		})
	}

	// A mensagem acabou de ser criada: ninguém pode ter reagido a ela ainda.
	return models.MessageWithAttachment{
		Message:       message,
		Attachments:   messageAttachments,
		Embeds:        messageEmbeds,
		UserReactions: []models.MessageUserReaction{},
	}, true, nil
}

// spoilerFileNamePrefix é o prefixo de nome de arquivo que o Discord usa para
// marcar um attachment como spoiler (sensível a maiúsculas, como lá).
const spoilerFileNamePrefix = "SPOILER_"

// hasSpoilerFileNamePrefix indica se o nome do attachment, como é gravado
// (sanitizado), começa com SPOILER_.
func hasSpoilerFileNamePrefix(originalFileName string) bool {
	return strings.HasPrefix(utils.SanitizeFileName(originalFileName), spoilerFileNamePrefix)
}

// validateSpoilerAttachments rejeita com ErrSpoilerOnEmbedAttachment um
// attachment marcado como spoiler que um embed usa como image ou thumbnail
// (attachment_name). Esse arquivo não entra nos attachments da mensagem e o
// embed não tem spoiler, então a marcação se perderia e a mídia apareceria
// aberta. Só a marcação explícita (spoiler_attachments) é rejeitada: o
// prefixo SPOILER_ vem no nome do arquivo, e uma ponte que repassa esse
// arquivo num embed não deve ter a mensagem recusada por isso. Ele também não
// esconde a mídia do embed.
func validateSpoilerAttachments(embeds []EmbedInput, attachments []AttachmentInput) error {
	embedNames := embedAttachmentNames(embeds)
	for _, att := range attachments {
		if att.Spoiler && embedNames[utils.SanitizeFileName(att.OriginalFileName)] {
			return ErrSpoilerOnEmbedAttachment
		}
	}
	return nil
}

// messageWithRelations monta a visão completa de uma mensagem já persistida
// (attachments com thumbnails e embeds atuais), usada nas respostas de retry
// idempotente de webhook para ter o mesmo shape da resposta de criação.
func messageWithRelations(ctx context.Context, message models.Message) (models.MessageWithAttachment, error) {
	attachments, err := storage.ListAttachmentsByMessage(ctx, message.ID)
	if err != nil {
		return models.MessageWithAttachment{}, err
	}
	messageAttachments := toMessageAttachments(attachments)
	if len(messageAttachments) > 0 {
		ids := make([]string, 0, len(messageAttachments))
		for _, a := range messageAttachments {
			ids = append(ids, a.ID)
		}
		thumbnails, err := storage.ListThumbnailsByAttachmentIDs(ctx, ids)
		if err != nil {
			return models.MessageWithAttachment{}, err
		}
		setAttachmentThumbnails(&messageAttachments, thumbnails)
	}

	embedsByMessage, err := ListMessageEmbeds(ctx, []string{message.ID})
	if err != nil {
		return models.MessageWithAttachment{}, err
	}

	return models.MessageWithAttachment{
		Message:       message,
		Attachments:   messageAttachments,
		Embeds:        embedsByMessage[message.ID],
		UserReactions: []models.MessageUserReaction{},
	}, nil
}

// EmbedUpdate é um link embed refetchado (cache expirado ou URL nova com upsert)
// e as mensagens já vinculadas a ele — alvos do evento message_embeds_update (o
// objeto do embed mudou no banco e os clientes com a versão antiga precisam
// atualizar).
type EmbedUpdate struct {
	Embed    models.Embed
	Messages []models.EmbedMessageRef
}

// embedBudget retorna o orçamento que sobra para o crawler depois dos embeds
// customizados já gravados na mensagem: quantos embeds ainda cabem (10 no
// total) e quanto texto ainda cabe (6000 no total) (§5).
func embedBudget(customs []models.Embed) (int, int) {
	remainingText := embedTotalTextMax
	for _, e := range customs {
		remainingText -= embedTextLength(e)
	}
	return maxEmbedsPerMessage - len(customs), remainingText
}

// XProxyGIFProcessingTimeout is the minimum end-to-end budget for an animated
// WebP served by an X media proxy. Its synchronous WebP decode, GIF encode and
// media persistence must all finish before the crawler context expires.
const xProxyGIFProcessingTimeout = 30 * time.Second

// EN-US: Leave time for the embed document, optional oEmbed fallback, thumbnail and persistence.
// PT-BR: Reserva tempo para o documento incorporado, oEmbed opcional, miniatura e persistência.
const redditPreviewTimeout = 20 * time.Second

func embedCrawlTimeout(budget time.Duration, rawURLs []string) time.Duration {
	for _, rawURL := range rawURLs {
		u, err := utils.NormalizeURL(rawURL)
		if err != nil {
			continue
		}
		if isXProxyTweetVideoWebPURL(u) && budget < xProxyGIFProcessingTimeout {
			budget = xProxyGIFProcessingTimeout
		}
		if isRedditPostURL(u) && budget < redditPreviewTimeout {
			budget = redditPreviewTimeout
		}
	}
	return budget
}

// crawlEmbeds extrai URLs do content e obtém/cria os link embeds (best-effort:
// qualquer falha é logada e a URL segue sem embed). O ctx carrega o budget total
// compartilhado entre as URLs (§6.1) e maxEmbeds/maxText limitam o resultado ao
// orçamento que sobrou na mensagem (os embeds customizados já ocupam parte dele).
//
// Embed cujo texto não cabe no orçamento é PULADO, não truncado: a row de um
// link embed é compartilhada por todas as mensagens que usam a mesma URL.
//
// Não vincula nada à mensagem. Retorna os embeds obtidos (vazio quando não há
// URL no content ou todos falharam) e os updates (embeds refetchados com as
// mensagens já vinculadas, consultadas ANTES do vínculo da mensagem atual — na
// criação a mensagem nova ainda não aparece; na edição os vínculos antigos ainda
// estão em vigor).
func crawlEmbeds(ctx context.Context, authorID, content string, maxEmbeds, maxText int) ([]models.Embed, []EmbedUpdate) {
	cfg := config.LoadConfig()
	if !cfg.LinkPreviewEnabled || content == "" || maxEmbeds <= 0 || maxText <= 0 {
		return nil, nil
	}

	budget := cfg.LinkPreviewTimeout
	if budget <= 0 {
		budget = 8 * time.Second
	}

	// LINK_PREVIEW_MAX_URLS continua sendo o teto de URLs do crawler; o
	// orçamento da mensagem (10 embeds menos os customizados) só pode reduzir
	// esse teto, nunca aumentá-lo.
	maxURLs := cfg.LinkPreviewMaxURLs
	if maxEmbeds < maxURLs {
		maxURLs = maxEmbeds
	}
	rawURLs := extractEmbedURLs(content, maxURLs)
	// Conversão WebP -> GIF é síncrona e consome CPU antes da gravação no banco.
	// Não deixe o timeout curto padrão de link preview expirar justamente na
	// etapa final de persistência desse tipo específico de mídia.
	budget = embedCrawlTimeout(budget, rawURLs)
	embedCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	var embeds []models.Embed
	var updates []EmbedUpdate
	remainingText := maxText
	for _, rawURL := range rawURLs {
		embed, refetched, err := GetOrCreateEmbed(embedCtx, authorID, rawURL)
		if err != nil {
			utils.Errorf("embed para %s pulado: %v", rawURL, err)
			continue
		}
		textLen := embedTextLength(embed)
		if textLen > remainingText {
			utils.Errorf("embed para %s pulado: excede o texto restante da mensagem", rawURL)
			continue
		}
		remainingText -= textLen
		embeds = append(embeds, embed)
		if refetched {
			// Refetch atualizou a row: as mensagens já vinculadas carregam o
			// objeto antigo. Sem vínculos (URL nova) não há update.
			refs, err := storage.ListMessageRefsByEmbedID(embedCtx, embed.ID)
			if err != nil {
				utils.Errorf("falha ao listar as mensagens do embed %s: %v", embed.ID, err)
				continue
			}
			if len(refs) > 0 {
				updates = append(updates, EmbedUpdate{Embed: embed, Messages: refs})
			}
		}
	}

	return embeds, updates
}

// ProcessMessageEmbeds processa em background os link embeds de uma mensagem
// recém-criada (best-effort) e vincula os obtidos. Chamado por uma goroutine
// após a criação da mensagem (o crawl não pode bloquear a resposta HTTP).
// customs são os embeds customizados já gravados na mensagem: eles consomem o
// orçamento de quantidade e de texto do crawler. Retorna os embeds vinculados
// (vazio quando não há URL no content ou todos falharam) e os updates (embeds
// refetchados com as mensagens já vinculadas — alvos do evento
// message_embeds_update; a mensagem nova não aparece nos updates, pois o vínculo
// é gravado depois da consulta).
func ProcessMessageEmbeds(ctx context.Context, messageID, authorID, content string, customs []models.Embed) ([]models.Embed, []EmbedUpdate) {
	maxEmbeds, maxText := embedBudget(customs)
	embeds, updates := crawlEmbeds(ctx, authorID, content, maxEmbeds, maxText)
	if len(embeds) == 0 {
		return nil, updates
	}

	embedIDs := make([]string, 0, len(embeds))
	for _, e := range embeds {
		embedIDs = append(embedIDs, e.ID)
	}
	if err := storage.AddMessageEmbeds(ctx, messageID, embedIDs); err != nil {
		utils.Errorf("falha ao vincular embeds à mensagem %s: %v", messageID, err)
		return nil, updates
	}

	return embeds, updates
}

// ProcessEditedMessageEmbeds processa em background os link embeds de uma
// mensagem editada (best-effort), substitui apenas os vínculos de link (os
// embeds customizados são substituídos junto da edição da mensagem) e retorna os
// link embeds adicionados e removidos (delta em relação aos vínculos anteriores)
// e os updates (embeds refetchados com as mensagens já vinculadas — alvos do
// evento message_embeds_update; a consulta roda com os vínculos antigos em
// vigor, então a mensagem editada aparece quando ainda está vinculada).
// Content vazio limpa os vínculos de link. Chamado por uma goroutine após a
// edição da mensagem.
func ProcessEditedMessageEmbeds(ctx context.Context, messageID, authorID, content string, customs []models.Embed) (added, removed []models.Embed, updates []EmbedUpdate) {
	old, err := storage.ListEmbedsByMessageIDs(ctx, []string{messageID})
	if err != nil {
		utils.Errorf("falha ao listar embeds da mensagem %s: %v", messageID, err)
		return nil, nil, nil
	}
	oldLinks := make([]models.Embed, 0, len(old[messageID]))
	oldByID := make(map[string]models.Embed, len(old[messageID]))
	for _, e := range old[messageID] {
		if e.SourceType != embedSourceLink {
			continue
		}
		oldLinks = append(oldLinks, e)
		oldByID[e.ID] = e
	}

	maxEmbeds, maxText := embedBudget(customs)
	newEmbeds, updates := crawlEmbeds(ctx, authorID, content, maxEmbeds, maxText)
	newByID := make(map[string]models.Embed, len(newEmbeds))
	newIDs := make([]string, 0, len(newEmbeds))
	for _, e := range newEmbeds {
		newByID[e.ID] = e
		newIDs = append(newIDs, e.ID)
	}

	// Substitui todos os vínculos de link (content vazio / sem embeds → limpa):
	// o conteúdo mudou, então embed de URL que saiu do content não pode
	// permanecer.
	if err := storage.ReplaceMessageLinkEmbeds(ctx, messageID, newIDs); err != nil {
		utils.Errorf("falha ao substituir embeds da mensagem %s: %v", messageID, err)
		return nil, nil, updates
	}

	for _, e := range newEmbeds {
		if _, ok := oldByID[e.ID]; !ok {
			added = append(added, e)
		}
	}
	for _, e := range oldLinks {
		if _, ok := newByID[e.ID]; !ok {
			removed = append(removed, e)
		}
	}
	return added, removed, updates
}

// ListMessageEmbeds retorna a lista atual de embeds de cada mensagem (monta o
// payload do evento message_embeds_update). Mensagens sem embed não aparecem no
// mapa.
func ListMessageEmbeds(ctx context.Context, messageIDs []string) (map[string][]models.Embed, error) {
	return storage.ListEmbedsByMessageIDs(ctx, messageIDs)
}

// EditMessage edita o conteúdo de uma mensagem (README:
// PUT /messages/:message_id). Somente o autor da mensagem pode editá-la.
// Content vazio é aceito e limpa o texto da mensagem (NULL); os attachments
// não são afetados.
// embeds é a nova lista completa de embeds customizados da mensagem (array
// vazio limpa os embeds customizados). Os embeds de link NÃO são substituídos
// aqui: o crawl do content novo roda em background
// (ProcessEditedMessageEmbeds, chamado por uma goroutine no handler) e as
// mudanças chegam via WS message_embeds_update. A resposta retorna apenas os
// embeds customizados.
// Retorna ErrMessageNotFound quando a mensagem não existe, ErrInvalidInput
// quando content excede 8192 caracteres, ErrInvalidEmbed quando um embed
// customizado viola os limites de embed e ErrPermissionDenied quando o
// usuário não é o autor.
// EditMessage edita uma mensagem humana: o autor deve ser o autor da mensagem.
func EditMessage(ctx context.Context, messageID, authorID, content string, embeds []EmbedInput) (models.MessageWithAttachment, error) {
	return editMessageAs(ctx, messageID, authorID, "", content, embeds)
}

// EditWebhookMessage edita uma mensagem enviada por webhook: somente o mesmo
// webhook pode editar suas próprias mensagens (ver editMessageAs).
func EditWebhookMessage(ctx context.Context, w models.Webhook, messageID, content string, embeds []EmbedInput) (models.MessageWithAttachment, error) {
	return editMessageAs(ctx, messageID, "", w.ID, content, embeds)
}

// editMessageAs é a edição comum de mensagens humanas e de webhook. A
// autorização é por posse: mensagem humana exige authorID igual ao autor;
// mensagem de webhook exige webhook_id igual ao do webhook que a enviou.
// Isso também impede um humano de editar mensagem de webhook (AuthorID é NULL)
// e um webhook de editar mensagem humana.
func editMessageAs(ctx context.Context, messageID, authorID, webhookID, content string, embeds []EmbedInput) (models.MessageWithAttachment, error) {
	if messageID == "" {
		return models.MessageWithAttachment{}, ErrMessageNotFound
	}
	if (authorID == "" && webhookID == "") || utf8.RuneCountInString(content) > maxMessageContentLength {
		return models.MessageWithAttachment{}, ErrInvalidInput
	}
	if err := validateCustomEmbeds(embeds); err != nil {
		return models.MessageWithAttachment{}, err
	}

	message, err := storage.GetMessageByID(ctx, messageID)
	if errors.Is(err, storage.ErrNotFound) {
		return models.MessageWithAttachment{}, ErrMessageNotFound
	}
	if err != nil {
		return models.MessageWithAttachment{}, err
	}

	if (webhookID == "" && (message.AuthorID == nil || *message.AuthorID != authorID)) ||
		(webhookID != "" && (message.WebhookID == nil || *message.WebhookID != webhookID)) {
		return models.MessageWithAttachment{}, ErrPermissionDenied
	}
	if channel, err := storage.GetChannelByID(ctx, message.ChannelID); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return models.MessageWithAttachment{}, ErrChannelNotFound
		}
		return models.MessageWithAttachment{}, err
	} else if channel.Type == "dm" {
		member, blocked, err := storage.DirectConversationAccess(ctx, channel.ID, authorID)
		if err != nil {
			return models.MessageWithAttachment{}, err
		}
		if !member {
			return models.MessageWithAttachment{}, ErrPermissionDenied
		}
		if blocked {
			return models.MessageWithAttachment{}, ErrDirectMessageBlocked
		}
	}

	// content vazio vira NULL (limpa o texto da mensagem)
	var contentPtr *string
	if content != "" {
		contentPtr = &content
	}

	updated, err := storage.UpdateMessage(ctx, messageID, models.Message{Content: contentPtr})
	if errors.Is(err, storage.ErrNotFound) {
		return models.MessageWithAttachment{}, ErrMessageNotFound
	}
	if err != nil {
		return models.MessageWithAttachment{}, err
	}

	// Quando presentes, substitui os embeds customizados da mensagem; quando
	// ausentes, conserva os embeds existentes (edição apenas do texto).
	// Os embeds de link ficam intactos aqui:
	// são substituídos pelo crawl em background.
	oldEmbeds, err := storage.ListEmbedsByMessageIDs(ctx, []string{updated.ID})
	if err != nil {
		return models.MessageWithAttachment{}, err
	}
	var oldCustomIDs []string
	for _, e := range oldEmbeds[updated.ID] {
		if e.SourceType == embedSourceCustom {
			oldCustomIDs = append(oldCustomIDs, e.ID)
		}
	}

	// Omission of "embeds" means text-only edit: keep the existing custom
	// embeds and their media/IDs. An explicit [] replaces them with none.
	// Never recreate old embeds from their public presentation model: that
	// would lose private media references and create orphan rows.
	var messageEmbeds []models.Embed
	if embeds == nil {
		for _, existing := range oldEmbeds[updated.ID] {
			if existing.SourceType == embedSourceCustom {
				messageEmbeds = append(messageEmbeds, existing)
			}
		}
	} else {
		if webhookID == "" {
			mediaOwner := authorID
			messageEmbeds, err = CreateCustomEmbeds(ctx, mediaOwner, embeds)
			if err != nil {
				return models.MessageWithAttachment{}, err
			}
		} else {
			// Embeds customizados de webhook pertencem ao criador da credencial.
			hook, _, err := storage.GetActiveWebhookWithHash(ctx, webhookID)
			if err != nil {
				return models.MessageWithAttachment{}, ErrPermissionDenied
			}
			messageEmbeds, err = CreateCustomEmbeds(ctx, hook.CreatedBy, embeds)
			if err != nil {
				return models.MessageWithAttachment{}, err
			}
		}
		newCustomIDs := make([]string, 0, len(messageEmbeds))
		for _, e := range messageEmbeds {
			newCustomIDs = append(newCustomIDs, e.ID)
		}
		if err := storage.ReplaceMessageCustomEmbeds(ctx, updated.ID, newCustomIDs, oldCustomIDs); err != nil {
			return models.MessageWithAttachment{}, err
		}
	}

	attachments, err := storage.ListAttachmentsByMessage(ctx, updated.ID)
	if err != nil {
		return models.MessageWithAttachment{}, err
	}
	messageAttachments := toMessageAttachments(attachments)
	if len(attachments) > 0 {
		attachmentIDs := make([]string, 0, len(attachments))
		for _, a := range attachments {
			attachmentIDs = append(attachmentIDs, a.ID)
		}
		thumbnails, err := storage.ListThumbnailsByAttachmentIDs(ctx, attachmentIDs)
		if err != nil {
			return models.MessageWithAttachment{}, err
		}
		setAttachmentThumbnails(&messageAttachments, thumbnails)
	}

	// Link embeds NÃO são processados aqui: o crawl bloquearia a resposta. São
	// processados em background (ProcessEditedMessageEmbeds, chamado por uma
	// goroutine no handler) e as mudanças chegam via WS message_embeds_update.
	reactionCounts, err := storage.ReactionCountsByMessages(ctx, []string{updated.ID})
	if err != nil {
		return models.MessageWithAttachment{}, err
	}
	// Reações do "autor" só fazem sentido para mensagem humana: webhook não é
	// usuário, então a resposta de edição carrega userReactions vazio.
	userReactions := map[string][]models.MessageUserReaction{}
	if authorID != "" {
		userReactions, err = storage.UserReactionsByMessages(ctx, []string{updated.ID}, authorID)
		if err != nil {
			return models.MessageWithAttachment{}, err
		}
	}

	if webhookID == "" {
		RecordAudit(ctx, AuditEntry{
			ActorID:    authorID,
			Action:     ActionMessageEdit,
			EntityType: EntityMessage,
			EntityID:   &updated.ID,
			Metadata:   map[string]any{"channel_id": updated.ChannelID},
		})
	} else {
		// Ação de máquina vinculada ao webhook autenticado (actor_id NULL).
		RecordAudit(ctx, AuditEntry{
			Action:     ActionMessageEdit,
			EntityType: EntityMessage,
			EntityID:   &updated.ID,
			Metadata:   map[string]any{"channel_id": updated.ChannelID, "webhook_id": webhookID},
		})
	}

	return models.MessageWithAttachment{
		Message:       updated,
		Attachments:   messageAttachments,
		Embeds:        messageEmbeds,
		Reactions:     reactionCounts[updated.ID],
		UserReactions: userReactions[updated.ID],
	}, nil
}

// toMessageAttachments converte os attachments completos na informação mínima
// exposta nas respostas de mensagens.
func toMessageAttachments(attachments []models.Attachments) []models.MessageAttachment {
	converted := make([]models.MessageAttachment, 0, len(attachments))
	for _, attachment := range attachments {
		converted = append(converted, models.MessageAttachment{
			ID:               attachment.ID,
			MimeType:         attachment.MimeType,
			OriginalFileName: attachment.OriginalFileName,
			SizeBytes:        attachment.SizeBytes,
			Width:            attachment.Width,
			Height:           attachment.Height,
			CreatedAt:        attachment.CreatedAt,
			ModerationStatus: attachment.ModerationStatus,
			Spoiler:          attachment.Spoiler,
		})
	}
	return converted
}

// DeleteMessage exclui uma mensagem (README: DELETE /messages/:message_id).
// O autor da mensagem ou um usuário com a permissão delete_messages do canal
// pode excluí-la (o dono do servidor do canal sempre pode). A permissão
// delete_messages precisa ser concedida explicitamente em uma role; ela não
// é livre em canal aberto.
// Retorna o channel_id da mensagem excluída (para o evento WebSocket de
// exclusão) e ErrMessageNotFound quando a mensagem não existe ou
// ErrPermissionDenied quando o usuário não pode excluí-la.
// DeleteWebhookMessage exclui somente mensagens enviadas por este webhook:
// a mensagem deve existir, ter webhook_id igual ao do webhook e estar no
// canal do webhook. Retorna o channel_id excluído (evento WebSocket) e
// ErrMessageNotFound quando a mensagem não existe ou ErrPermissionDenied
// quando pertence a outro remetente/canal.
func DeleteWebhookMessage(ctx context.Context, w models.Webhook, messageID string) (string, error) {
	message, err := storage.GetMessageByID(ctx, messageID)
	if errors.Is(err, storage.ErrNotFound) {
		return "", ErrMessageNotFound
	}
	if err != nil {
		return "", err
	}
	if message.WebhookID == nil || *message.WebhookID != w.ID || message.ChannelID != w.ChannelID {
		return "", ErrPermissionDenied
	}

	if err := deleteMessage(ctx, messageID); err != nil {
		return "", err
	}

	// Ação de máquina vinculada ao webhook autenticado (actor_id NULL).
	RecordAudit(ctx, AuditEntry{
		Action:     ActionMessageDelete,
		EntityType: EntityMessage,
		EntityID:   &messageID,
		Metadata:   map[string]any{"channel_id": message.ChannelID, "webhook_id": w.ID},
	})
	return message.ChannelID, nil
}

func DeleteMessage(ctx context.Context, messageID, authorID string) (string, error) {
	if messageID == "" {
		return "", ErrMessageNotFound
	}
	if authorID == "" {
		return "", ErrInvalidInput
	}

	message, err := storage.GetMessageByID(ctx, messageID)
	if errors.Is(err, storage.ErrNotFound) {
		return "", ErrMessageNotFound
	}
	if err != nil {
		return "", err
	}

	if message.AuthorID == nil || *message.AuthorID != authorID {
		channel, err := storage.GetChannelByID(ctx, message.ChannelID)
		if errors.Is(err, storage.ErrNotFound) {
			return "", ErrChannelNotFound
		}
		if err != nil {
			return "", err
		}

		allowed, err := userHasChannelPermission(ctx, channel, authorID, false, func(p models.ChannelPermission) bool {
			return p.DeleteMessages
		})
		if err != nil {
			return "", err
		}
		if !allowed {
			return "", ErrPermissionDenied
		}
	}

	if err := deleteMessage(ctx, messageID); err != nil {
		return "", err
	}

	RecordAudit(ctx, AuditEntry{
		ActorID:    authorID,
		Action:     ActionMessageDelete,
		EntityType: EntityMessage,
		EntityID:   &messageID,
		Metadata:   map[string]any{"channel_id": message.ChannelID},
	})

	return message.ChannelID, nil
}

// deleteMessage exclui a mensagem e mapeia o erro de registro inexistente.
func deleteMessage(ctx context.Context, messageID string) error {
	if err := storage.DeleteMessage(ctx, messageID); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return ErrMessageNotFound
		}
		return err
	}

	return nil
}

// PinMessage fixa uma mensagem em um canal
// (POST /channels/:channel_id/messages/:message_id/pin). A mensagem deve
// existir e pertencer ao canal da URL. O usuário precisa da permissão
// pin_message em ao menos uma das roles do servidor (o dono do servidor sempre
// pode). A operação é idempotente: fixar uma mensagem já pinada retorna o
// registro existente sem alterar nada.
// Retorna ErrInvalidInput quando um parâmetro está ausente,
// ErrMessageNotFound quando a mensagem não existe ou não pertence ao canal,
// ErrPermissionDenied quando o usuário não tem pin_message e
// ErrTooManyPinnedMessages quando o canal já tem 100 mensagens pinadas.
// O segundo valor de retorno (created) indica se o pin foi criado agora
// (true) ou se já existia (false).
func PinMessage(ctx context.Context, channelID, messageID, userID string) (models.PinnedMessage, bool, error) {
	if channelID == "" || messageID == "" || userID == "" {
		return models.PinnedMessage{}, false, ErrInvalidInput
	}

	message, err := storage.GetMessageByID(ctx, messageID)
	if errors.Is(err, storage.ErrNotFound) {
		return models.PinnedMessage{}, false, ErrMessageNotFound
	}
	if err != nil {
		return models.PinnedMessage{}, false, err
	}

	// A mensagem deve pertencer ao canal da URL.
	if message.ChannelID != channelID {
		return models.PinnedMessage{}, false, ErrMessageNotFound
	}

	channel, err := storage.GetChannelByID(ctx, channelID)
	if errors.Is(err, storage.ErrNotFound) {
		return models.PinnedMessage{}, false, ErrChannelNotFound
	}
	if err != nil {
		return models.PinnedMessage{}, false, err
	}
	allowed := false
	if channel.Type == "dm" {
		allowed, err = userHasChannelPermission(ctx, channel, userID, true, func(models.ChannelPermission) bool { return true })
	} else {
		allowed, err = userHasRolePermission(ctx, userID, func(p models.RolePermissions) bool {
			return p.PinMessage
		})
	}
	if err != nil {
		return models.PinnedMessage{}, false, err
	}
	if !allowed {
		return models.PinnedMessage{}, false, ErrPermissionDenied
	}

	pinned, created, err := storage.PinMessage(ctx, channelID, messageID, userID)
	if errors.Is(err, storage.ErrPinnedLimitReached) {
		return models.PinnedMessage{}, false, ErrTooManyPinnedMessages
	}
	if err != nil {
		return models.PinnedMessage{}, false, err
	}

	if created {
		RecordAudit(ctx, AuditEntry{
			ActorID:    userID,
			Action:     ActionMessagePin,
			EntityType: EntityMessage,
			EntityID:   &messageID,
			Metadata:   map[string]any{"channel_id": channelID},
		})
	}

	return pinned, created, nil
}

// UnpinMessage remove a fixação de uma mensagem em um canal
// (DELETE /channels/:channel_id/messages/:message_id/pin). A mensagem deve
// existir e pertencer ao canal da URL. O usuário precisa da permissão
// read_channel do canal e da permissão pin_message em ao menos uma das roles
// do servidor (o dono do servidor sempre pode).
// Retorna ErrInvalidInput quando um parâmetro está ausente,
// ErrMessageNotFound quando a mensagem não existe ou não pertence ao canal,
// ErrPermissionDenied quando o usuário não pode ler o canal ou não tem
// pin_message, e ErrMessageNotPinned quando a mensagem não está pinada.
// O valor de retorno (removed) é true quando a fixação foi removida.
func UnpinMessage(ctx context.Context, channelID, messageID, userID string) (bool, error) {
	if channelID == "" || messageID == "" || userID == "" {
		return false, ErrInvalidInput
	}

	message, err := storage.GetMessageByID(ctx, messageID)
	if errors.Is(err, storage.ErrNotFound) {
		return false, ErrMessageNotFound
	}
	if err != nil {
		return false, err
	}

	// A mensagem deve pertencer ao canal da URL.
	if message.ChannelID != channelID {
		return false, ErrMessageNotFound
	}

	channel, err := storage.GetChannelByID(ctx, channelID)
	if errors.Is(err, storage.ErrNotFound) {
		return false, ErrChannelNotFound
	}
	if err != nil {
		return false, err
	}

	allowed, err := userHasChannelPermission(ctx, channel, userID, true, func(p models.ChannelPermission) bool {
		return p.ReadChannel
	})
	if err != nil {
		return false, err
	}
	if !allowed {
		return false, ErrPermissionDenied
	}

	if channel.Type != "dm" {
		allowed, err = userHasRolePermission(ctx, userID, func(p models.RolePermissions) bool {
			return p.PinMessage
		})
		if err != nil {
			return false, err
		}
		if !allowed {
			return false, ErrPermissionDenied
		}
	}

	removed, err := storage.UnpinMessage(ctx, channelID, messageID)
	if err != nil {
		return false, err
	}
	if !removed {
		return false, ErrMessageNotPinned
	}

	RecordAudit(ctx, AuditEntry{
		ActorID:    userID,
		Action:     ActionMessageUnpin,
		EntityType: EntityMessage,
		EntityID:   &messageID,
		Metadata:   map[string]any{"channel_id": channelID},
	})

	return true, nil
}

// ListPinnedMessages lista as mensagens pinadas de um canal com attachments,
// embeds, thumbnails e reações, na ordem em que foram fixadas (README:
// GET /channels/:channel_id/pinned).
// O dono do servidor do canal sempre pode ler; em canais sem roles com
// permissões definidas a leitura é livre para todos; nos demais, o usuário
// precisa da permissão read_channel em ao menos uma das roles do servidor.
// Retorna ErrChannelNotFound quando o canal não existe e
// ErrPermissionDenied quando o usuário não pode ler o canal.
func ListPinnedMessages(ctx context.Context, channelID, userID string) (models.PinnedMessageList, error) {
	if channelID == "" {
		return models.PinnedMessageList{}, ErrChannelNotFound
	}

	channel, err := storage.GetChannelByID(ctx, channelID)
	if errors.Is(err, storage.ErrNotFound) {
		return models.PinnedMessageList{}, ErrChannelNotFound
	}
	if err != nil {
		return models.PinnedMessageList{}, err
	}

	allowed, err := userHasChannelPermission(ctx, channel, userID, true, func(p models.ChannelPermission) bool {
		return p.ReadChannel
	})
	if err != nil {
		return models.PinnedMessageList{}, err
	}
	if !allowed {
		return models.PinnedMessageList{}, ErrPermissionDenied
	}

	messages, err := storage.ListPinnedMessagesWithAttachmentsByChannel(ctx, channelID)
	if err != nil {
		return models.PinnedMessageList{}, err
	}

	messageIDs := make([]string, 0, len(messages))
	attachmentIDs := make([]string, 0)
	for _, m := range messages {
		messageIDs = append(messageIDs, m.ID)
		for _, a := range m.Attachments {
			attachmentIDs = append(attachmentIDs, a.ID)
		}
	}

	embedsByMessage, err := storage.ListEmbedsByMessageIDs(ctx, messageIDs)
	if err != nil {
		return models.PinnedMessageList{}, err
	}
	thumbnails, err := storage.ListThumbnailsByAttachmentIDs(ctx, attachmentIDs)
	if err != nil {
		return models.PinnedMessageList{}, err
	}
	reactionCounts, err := storage.ReactionCountsByMessages(ctx, messageIDs)
	if err != nil {
		return models.PinnedMessageList{}, err
	}
	userReactions, err := storage.UserReactionsByMessages(ctx, messageIDs, userID)
	if err != nil {
		return models.PinnedMessageList{}, err
	}
	for i := range messages {
		messages[i].Embeds = embedsByMessage[messages[i].ID]
		messages[i].Reactions = reactionCounts[messages[i].ID]
		messages[i].UserReactions = userReactions[messages[i].ID]
		setAttachmentThumbnails(&messages[i].Attachments, thumbnails)
	}

	return models.PinnedMessageList{ChannelID: channelID, Pinned: messages}, nil
}

// userHasChannelPermission verifica se o usuário possui a permissão de canal
// informada. O dono do servidor possui implicitamente todas as permissões
// (mesma regra do middleware de permissão de roles).
//
// O parâmetro freeIfOpen controla o comportamento em canal aberto (canal sem
// roles com permissões definidas): quando true, a permissão é livre para
// todos (usado para read_channel e send_messages); quando false, a permissão
// precisa ser concedida explicitamente em uma role mesmo em canal aberto
// (usado para delete_messages). Nos demais casos, o usuário precisa da
// permissão em ao menos uma das roles atribuídas a ele.
func userHasChannelPermission(ctx context.Context, channel models.Channel, userID string, freeIfOpen bool, hasPermission func(models.ChannelPermission) bool) (bool, error) {
	if channel.Type == "dm" {
		if !freeIfOpen {
			return false, nil
		}
		member, blocked, err := storage.DirectConversationAccess(ctx, channel.ID, userID)
		if errors.Is(err, storage.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return member && !blocked, nil
	}

	server, err := storage.GetServer(ctx)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return false, err
	}

	if server.OwnerID != nil && *server.OwnerID == userID {
		return true, nil
	}

	if freeIfOpen && len(channel.Permissions) == 0 {
		return true, nil
	}

	roles, err := storage.GetRolesByUser(ctx, userID)
	if err != nil {
		return false, err
	}

	for _, role := range roles {
		if permission, ok := channel.Permissions[role.ID]; ok && hasPermission(permission) {
			return true, nil
		}
	}

	return false, nil
}

// userHasRolePermission verifica se o usuário possui a permissão de role
// informada. O dono do servidor possui implicitamente todas as permissões
// (mesma regra do middleware de permissão de roles); os demais usuários
// precisam da permissão em ao menos uma das roles atribuídas a eles.
func userHasRolePermission(ctx context.Context, userID string, hasPermission func(models.RolePermissions) bool) (bool, error) {
	server, err := storage.GetServer(ctx)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		return false, err
	}

	if server.OwnerID != nil && *server.OwnerID == userID {
		return true, nil
	}

	roles, err := storage.GetRolesByUser(ctx, userID)
	if err != nil {
		return false, err
	}

	for _, role := range roles {
		if hasPermission(role.Permissions) {
			return true, nil
		}
	}

	return false, nil
}
