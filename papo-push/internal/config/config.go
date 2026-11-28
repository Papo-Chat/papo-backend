// Package config carrega a configuração do papo-push a partir das variáveis
// de ambiente (godotenv + fallbacks). O worker é o único processo que possui
// credenciais de entrega (FCM direto ou relay remoto), uma por app.
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
	"github.com/sirupsen/logrus"
)

// FCMProvider é o provider (transporte) do Firebase Cloud Messaging, o único
// pelo qual o papo-push entrega hoje.
const FCMProvider = "fcm"

// appIDRe é o formato aceito de um app_id (no FCM, o ID do projeto Firebase).
// O backend valida o app_id do registro com a mesma regra.
var appIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// App identifica um app a que o papo-push entrega: o provider e o app_id nele
// (no FCM, o ID do projeto Firebase com que o app foi compilado). Um token só
// aceita push das credenciais do app que o gerou.
type App struct {
	Provider string
	AppID    string
}

// String devolve "provider/app_id", para logs e mensagens de erro.
func (a App) String() string {
	return a.Provider + "/" + a.AppID
}

// RelayConfig é um relay remoto que entrega pelo FCM em nome de um app: o
// relay guarda a credencial do projeto, o papo-push só conhece URL e token.
type RelayConfig struct {
	AppID string
	URL   string
	Token string
}

// AppConfig é como entregar a um app: FCM direto (Credentials, o arquivo do
// service account do projeto) ou relay remoto (RelayURL + RelayToken).
type AppConfig struct {
	App
	Credentials string
	RelayURL    string
	RelayToken  string
}

// IsRelay indica se o app é entregue por relay remoto (senão, FCM direto).
func (a AppConfig) IsRelay() bool {
	return a.RelayURL != ""
}

// Config é a configuração do papo-push.
type Config struct {
	// Banco (mesmo PostgreSQL do backend).
	DatabaseURL string

	// FCMCredentials são os arquivos de service account do FCM direto, um por
	// projeto Firebase (PUSH_FCM_CREDENTIALS, ou GOOGLE_APPLICATION_CREDENTIALS
	// quando não há PUSH_FCM_CREDENTIALS nem PUSH_FCM_RELAYS).
	// O app_id de cada um é o project_id que o próprio arquivo traz.
	FCMCredentials []string
	// FCMRelays são os relays de PUSH_FCM_RELAYS, cada um com o app_id que
	// atende e o token de PUSH_FCM_RELAY_TOKENS.
	FCMRelays []RelayConfig

	// LegacyProviders são os nomes de PUSH_PROVIDERS, a configuração
	// anterior; o papo-push avisa no log que ela está obsoleta.
	LegacyProviders []string

	// retired lista as variáveis de relay antigas definidas (FCM_RELAY_*,
	// PUSH_PROVIDER_<NOME>_RELAY_*), que Validate recusa em vez de ignorar.
	retired []string
	// relaysErr é o erro de leitura de PUSH_FCM_RELAYS/PUSH_FCM_RELAY_TOKENS.
	relaysErr error

	// Worker.
	PushWorkers        int
	PushBatchSize      int
	PushMaxAttempts    int
	PushRequestTimeout time.Duration
	PushHealthPort     int
	PushPreview        string
}

// Load carrega a configuração a partir das variáveis de ambiente.
func Load() *Config {
	if err := godotenv.Load(); err != nil {
		logrus.Info("Arquivo .env não encontrado, usando variáveis de ambiente")
	}
	cfg := &Config{
		DatabaseURL:        getEnv("DATABASE_URL", ""),
		PushWorkers:        getEnvInt("PUSH_WORKERS", 2),
		PushBatchSize:      getEnvInt("PUSH_BATCH_SIZE", 50),
		PushMaxAttempts:    getEnvInt("PUSH_MAX_ATTEMPTS", 8),
		PushRequestTimeout: time.Duration(getEnvInt("PUSH_REQUEST_TIMEOUT", 5)) * time.Second,
		PushHealthPort:     getEnvInt("PUSH_HEALTH_PORT", 9473),
		PushPreview:        getEnv("PUSH_PREVIEW", "full"),
	}
	cfg.loadApps(os.LookupEnv)
	return cfg
}

// retiredVars são as variáveis do relay de um app só: elas não dizem de que
// projeto é o relay, então o papo-push recusa iniciar com elas.
var retiredVars = []string{"FCM_RELAY_URL", "FCM_RELAY_TOKEN"}

// legacyProviderPrefix devolve o prefixo das variáveis de um provider de
// PUSH_PROVIDERS: PUSH_PROVIDER_<NOME>_ (nome em maiúsculas, "-" vira "_").
func legacyProviderPrefix(name string) string {
	return "PUSH_PROVIDER_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_"
}

// loadApps lê as credenciais e os relays do ambiente. Itens vazios são
// ignorados; a validação fica em Validate.
func (c *Config) loadApps(lookup func(string) (string, bool)) {
	get := func(key string) string {
		v, _ := lookup(key)
		return strings.TrimSpace(v)
	}
	c.FCMCredentials = splitList(get("PUSH_FCM_CREDENTIALS"))
	c.FCMRelays, c.relaysErr = parseRelays(get("PUSH_FCM_RELAYS"), get("PUSH_FCM_RELAY_TOKENS"))
	c.retired = nil

	// PUSH_PROVIDERS é a configuração anterior, que dava um nome a cada
	// credencial. Sem PUSH_FCM_CREDENTIALS, os arquivos de
	// PUSH_PROVIDER_<NOME>_CREDENTIALS valem como a lista de credenciais (o nome
	// não importa mais: o app de cada um vem do próprio arquivo), para que um
	// servidor atualizado sem mexer no .env continue entregando. Um relay nesse
	// formato não diz de que projeto é e é recusado.
	c.LegacyProviders = splitList(get("PUSH_PROVIDERS"))
	for _, name := range c.LegacyProviders {
		prefix := legacyProviderPrefix(name)
		if cred := get(prefix + "CREDENTIALS"); cred != "" && len(splitList(get("PUSH_FCM_CREDENTIALS"))) == 0 {
			c.FCMCredentials = append(c.FCMCredentials, cred)
		}
		if get(prefix+"RELAY_URL") != "" || get(prefix+"RELAY_TOKEN") != "" {
			c.retired = append(c.retired, prefix+"RELAY_URL")
		}
	}

	// GOOGLE_APPLICATION_CREDENTIALS é a variável do servidor de um app só e
	// vale apenas sem nenhuma outra credencial nem relay: os .env criados pelo
	// exemplo antigo a trazem com o valor de exemplo ("credenciais"), e somá-la
	// à lista impedia o papo-push de iniciar.
	if len(c.FCMCredentials) == 0 && len(c.FCMRelays) == 0 && c.relaysErr == nil {
		if legacy := get("GOOGLE_APPLICATION_CREDENTIALS"); legacy != "" {
			c.FCMCredentials = []string{legacy}
		}
	}
	for _, key := range retiredVars {
		if get(key) != "" {
			c.retired = append(c.retired, key)
		}
	}
}

// splitList separa uma lista por vírgulas, sem espaços nas pontas nem itens vazios.
func splitList(value string) []string {
	var out []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// parsePairs lê uma lista "app_id=valor,app_id=valor" (só o primeiro "="
// separa) e devolve os valores e a ordem dos app_id. Os erros citam a
// variável e o app_id, nunca o valor, que pode ser um token.
func parsePairs(name, value string) (map[string]string, []string, error) {
	pairs := make(map[string]string)
	var order []string
	for _, item := range splitList(value) {
		appID, v, ok := strings.Cut(item, "=")
		appID, v = strings.TrimSpace(appID), strings.TrimSpace(v)
		if !ok || appID == "" || v == "" {
			return nil, nil, fmt.Errorf("item inválido em %s: use app_id=valor", name)
		}
		if _, dup := pairs[appID]; dup {
			return nil, nil, fmt.Errorf("app_id repetido em %s: %q", name, appID)
		}
		pairs[appID] = v
		order = append(order, appID)
	}
	return pairs, order, nil
}

// parseRelays junta PUSH_FCM_RELAYS (app_id=url) e PUSH_FCM_RELAY_TOKENS
// (app_id=token): todo relay precisa de um token, e todo token de um relay.
func parseRelays(urls, tokens string) ([]RelayConfig, error) {
	urlByApp, order, err := parsePairs("PUSH_FCM_RELAYS", urls)
	if err != nil {
		return nil, err
	}
	tokenByApp, tokenOrder, err := parsePairs("PUSH_FCM_RELAY_TOKENS", tokens)
	if err != nil {
		return nil, err
	}
	relays := make([]RelayConfig, 0, len(order))
	for _, appID := range order {
		token, ok := tokenByApp[appID]
		if !ok {
			return nil, fmt.Errorf("relay do app %q sem token em PUSH_FCM_RELAY_TOKENS", appID)
		}
		relays = append(relays, RelayConfig{AppID: appID, URL: urlByApp[appID], Token: token})
	}
	for _, appID := range tokenOrder {
		if _, ok := urlByApp[appID]; !ok {
			return nil, fmt.Errorf("token do app %q em PUSH_FCM_RELAY_TOKENS sem relay em PUSH_FCM_RELAYS", appID)
		}
	}
	return relays, nil
}

// validateApps valida a configuração de entrega sem ler os arquivos de
// credencial (isso fica em ResolveApps).
func (c *Config) validateApps() error {
	if len(c.retired) > 0 {
		return fmt.Errorf("%s não é mais usado: liste os arquivos de service account em PUSH_FCM_CREDENTIALS "+
			"(o app de cada um é o project_id do arquivo) e os relays em PUSH_FCM_RELAYS + PUSH_FCM_RELAY_TOKENS",
			strings.Join(c.retired, ", "))
	}
	if c.relaysErr != nil {
		return c.relaysErr
	}
	if len(c.FCMCredentials) == 0 && len(c.FCMRelays) == 0 {
		return fmt.Errorf("nenhum app de push configurado: defina PUSH_FCM_CREDENTIALS (FCM direto) " +
			"ou PUSH_FCM_RELAYS + PUSH_FCM_RELAY_TOKENS (relay)")
	}
	for _, r := range c.FCMRelays {
		if !appIDRe.MatchString(r.AppID) {
			return fmt.Errorf("app_id inválido em PUSH_FCM_RELAYS: %q (use %s)", r.AppID, appIDRe)
		}
	}
	return nil
}

// ResolveApps monta os apps de entrega: um por arquivo de credencial, com o
// app_id lido do arquivo por projectID, e um por relay. Um app configurado
// duas vezes é erro.
func (c *Config) ResolveApps(projectID func(credentialsFile string) (string, error)) ([]AppConfig, error) {
	apps := make([]AppConfig, 0, len(c.FCMCredentials)+len(c.FCMRelays))
	seen := make(map[App]struct{})
	add := func(a AppConfig) error {
		if _, dup := seen[a.App]; dup {
			return fmt.Errorf("app de push configurado duas vezes: %s", a.App)
		}
		seen[a.App] = struct{}{}
		apps = append(apps, a)
		return nil
	}
	for _, file := range c.FCMCredentials {
		id, err := projectID(file)
		if err != nil {
			return nil, err
		}
		if !appIDRe.MatchString(id) {
			return nil, fmt.Errorf("project_id inválido no service account %s: %q", file, id)
		}
		if err := add(AppConfig{App: App{Provider: FCMProvider, AppID: id}, Credentials: file}); err != nil {
			return nil, err
		}
	}
	for _, r := range c.FCMRelays {
		app := AppConfig{App: App{Provider: FCMProvider, AppID: r.AppID}, RelayURL: r.URL, RelayToken: r.Token}
		if err := add(app); err != nil {
			return nil, err
		}
	}
	return apps, nil
}

// ServiceAccountProjectID lê o project_id de um arquivo de service account do
// Google. O erro nunca traz o conteúdo do arquivo, que tem a chave privada.
func ServiceAccountProjectID(credentialsFile string) (string, error) {
	data, err := os.ReadFile(credentialsFile)
	if err != nil {
		return "", fmt.Errorf("falha ao ler o service account %s: %w", credentialsFile, err)
	}
	var account struct {
		ProjectID string `json:"project_id"`
	}
	if err := json.Unmarshal(data, &account); err != nil {
		return "", fmt.Errorf("service account %s não é um JSON válido", credentialsFile)
	}
	if account.ProjectID == "" {
		return "", fmt.Errorf("service account %s sem project_id", credentialsFile)
	}
	return account.ProjectID, nil
}

// Validate valida a configuração conforme o modo de entrega.
func (c *Config) Validate() error {
	if c.DatabaseURL == "" {
		return fmt.Errorf("DATABASE_URL ausente: defina a DSN do PostgreSQL")
	}
	if c.PushWorkers < 1 {
		c.PushWorkers = 1
	}
	if c.PushBatchSize < 1 {
		c.PushBatchSize = 50
	}
	if c.PushMaxAttempts < 1 {
		c.PushMaxAttempts = 8
	}
	if c.PushHealthPort <= 0 || c.PushHealthPort > 65535 {
		c.PushHealthPort = 9473
	}
	switch c.PushPreview {
	case "full", "generic", "hidden":
		// ok
	default:
		return fmt.Errorf("PUSH_PREVIEW inválido: use full, generic ou hidden")
	}
	return c.validateApps()
}

func getEnv(key string, defaultValue string) string {
	if value, exists := os.LookupEnv(key); exists {
		return value
	}
	return defaultValue
}

func getEnvInt(key string, defaultValue int) int {
	if value, exists := os.LookupEnv(key); exists {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			return parsed
		}
		logrus.Info("Valor inválido para " + key + ", usando padrão " + strconv.Itoa(defaultValue))
	}
	return defaultValue
}
