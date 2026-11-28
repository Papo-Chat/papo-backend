package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// lookupFrom cria um lookup de ambiente a partir de um mapa (sem tocar no
// ambiente real do processo).
func lookupFrom(env map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		v, ok := env[key]
		return v, ok
	}
}

// loaded devolve a configuração lida de env, com banco e prévia válidos.
func loaded(env map[string]string) *Config {
	c := &Config{DatabaseURL: "postgres://localhost/papo", PushPreview: "full"}
	c.loadApps(lookupFrom(env))
	return c
}

// TestLoadApps verifica a leitura das credenciais e dos relays do ambiente.
func TestLoadApps(t *testing.T) {
	cases := []struct {
		name   string
		env    map[string]string
		creds  []string
		relays []RelayConfig
	}{
		{"nada definido", map[string]string{}, nil, []RelayConfig{}},
		{
			"lista de credenciais com espaços e itens vazios",
			map[string]string{"PUSH_FCM_CREDENTIALS": " /a.json , ,/b.json "},
			[]string{"/a.json", "/b.json"},
			[]RelayConfig{},
		},
		{
			"só GOOGLE_APPLICATION_CREDENTIALS vale como a credencial",
			map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": " /g.json "},
			[]string{"/g.json"},
			[]RelayConfig{},
		},
		{
			"GOOGLE_APPLICATION_CREDENTIALS é ignorada com PUSH_FCM_CREDENTIALS",
			map[string]string{"PUSH_FCM_CREDENTIALS": "/a.json", "GOOGLE_APPLICATION_CREDENTIALS": "credenciais"},
			[]string{"/a.json"},
			[]RelayConfig{},
		},
		{
			"credenciais de PUSH_PROVIDERS viram a lista, na ordem, e GOOGLE_APPLICATION_CREDENTIALS é ignorada",
			map[string]string{
				"PUSH_PROVIDERS":                     " chris , desert-2 ,sem-credencial",
				"PUSH_PROVIDER_CHRIS_CREDENTIALS":    "./c.json",
				"PUSH_PROVIDER_DESERT_2_CREDENTIALS": " ./d.json ",
				"GOOGLE_APPLICATION_CREDENTIALS":     "credenciais",
			},
			[]string{"./c.json", "./d.json"},
			[]RelayConfig{},
		},
		{
			"PUSH_FCM_CREDENTIALS vence PUSH_PROVIDERS",
			map[string]string{
				"PUSH_FCM_CREDENTIALS":            "/a.json",
				"PUSH_PROVIDERS":                  "chris",
				"PUSH_PROVIDER_CHRIS_CREDENTIALS": "/c.json",
			},
			[]string{"/a.json"},
			[]RelayConfig{},
		},
		{
			"GOOGLE_APPLICATION_CREDENTIALS é ignorada com PUSH_FCM_RELAYS",
			map[string]string{
				"PUSH_FCM_RELAYS":                "app-a=https://r",
				"PUSH_FCM_RELAY_TOKENS":          "app-a=t",
				"GOOGLE_APPLICATION_CREDENTIALS": "credenciais",
			},
			nil,
			[]RelayConfig{{AppID: "app-a", URL: "https://r", Token: "t"}},
		},
		{
			"relays com token, na ordem de PUSH_FCM_RELAYS",
			map[string]string{
				"PUSH_FCM_RELAYS":       "app-b=https://b.example.com, app-a=https://a.example.com/x?y=1",
				"PUSH_FCM_RELAY_TOKENS": "app-a=tok=a, app-b=tok-b",
			},
			nil,
			[]RelayConfig{
				{AppID: "app-b", URL: "https://b.example.com", Token: "tok-b"},
				{AppID: "app-a", URL: "https://a.example.com/x?y=1", Token: "tok=a"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := loaded(tc.env)
			if c.relaysErr != nil {
				t.Fatalf("erro inesperado: %v", c.relaysErr)
			}
			if !reflect.DeepEqual(c.FCMCredentials, tc.creds) {
				t.Fatalf("credenciais = %v, esperado %v", c.FCMCredentials, tc.creds)
			}
			if !reflect.DeepEqual(c.FCMRelays, tc.relays) {
				t.Fatalf("relays = %+v, esperado %+v", c.FCMRelays, tc.relays)
			}
		})
	}
}

// TestValidateApps verifica os erros de configuração, sem ler arquivos.
func TestValidateApps(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		wantErr string // vazio = sem erro
	}{
		{"uma credencial", map[string]string{"PUSH_FCM_CREDENTIALS": "/a.json"}, ""},
		{"só GOOGLE_APPLICATION_CREDENTIALS", map[string]string{"GOOGLE_APPLICATION_CREDENTIALS": "/g.json"}, ""},
		{
			"um relay",
			map[string]string{"PUSH_FCM_RELAYS": "app-a=https://r", "PUSH_FCM_RELAY_TOKENS": "app-a=t"},
			"",
		},
		{"nada configurado", map[string]string{}, "nenhum app de push configurado"},
		{
			"PUSH_PROVIDERS com credenciais vale",
			map[string]string{
				"PUSH_PROVIDERS":                   "chris,desert",
				"PUSH_PROVIDER_CHRIS_CREDENTIALS":  "/c.json",
				"PUSH_PROVIDER_DESERT_CREDENTIALS": "/d.json",
				"GOOGLE_APPLICATION_CREDENTIALS":   "credenciais",
			},
			"",
		},
		{
			"relay de PUSH_PROVIDERS é recusado",
			map[string]string{
				"PUSH_PROVIDERS":                     "fcm,meu-fork",
				"PUSH_PROVIDER_FCM_CREDENTIALS":      "/a.json",
				"PUSH_PROVIDER_MEU_FORK_RELAY_URL":   "https://r",
				"PUSH_PROVIDER_MEU_FORK_RELAY_TOKEN": "t",
			},
			"PUSH_PROVIDER_MEU_FORK_RELAY_URL não é mais usado",
		},
		{
			"PUSH_PROVIDERS sem credencial nenhuma",
			map[string]string{"PUSH_PROVIDERS": "fcm"},
			"nenhum app de push configurado",
		},
		{
			"FCM_RELAY_URL antigo é recusado",
			map[string]string{"FCM_RELAY_URL": "https://r", "FCM_RELAY_TOKEN": "t"},
			"FCM_RELAY_URL, FCM_RELAY_TOKEN não é mais usado",
		},
		{
			"variáveis antigas vazias não contam",
			map[string]string{"PUSH_PROVIDERS": "", "FCM_RELAY_URL": " ", "PUSH_FCM_CREDENTIALS": "/a.json"},
			"",
		},
		{
			"relay sem token",
			map[string]string{"PUSH_FCM_RELAYS": "app-a=https://r"},
			`relay do app "app-a" sem token`,
		},
		{
			"token sem relay",
			map[string]string{
				"PUSH_FCM_RELAYS":       "app-a=https://r",
				"PUSH_FCM_RELAY_TOKENS": "app-a=t,app-b=t",
			},
			`token do app "app-b"`,
		},
		{"relay sem igual", map[string]string{"PUSH_FCM_RELAYS": "https://r"}, "item inválido em PUSH_FCM_RELAYS"},
		{"relay sem url", map[string]string{"PUSH_FCM_RELAYS": "app-a="}, "item inválido em PUSH_FCM_RELAYS"},
		{
			"relay repetido",
			map[string]string{"PUSH_FCM_RELAYS": "app-a=https://r,app-a=https://s"},
			"app_id repetido em PUSH_FCM_RELAYS",
		},
		{
			"app_id de relay inválido",
			map[string]string{"PUSH_FCM_RELAYS": "app a=https://r", "PUSH_FCM_RELAY_TOKENS": "app a=t"},
			"app_id inválido",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := loaded(tc.env).Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("erro inesperado: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("erro = %v, esperado conter %q", err, tc.wantErr)
			}
		})
	}
}

// TestValidateTokenNeverInError garante que um token de relay nunca aparece
// numa mensagem de erro.
func TestValidateTokenNeverInError(t *testing.T) {
	err := loaded(map[string]string{
		"PUSH_FCM_RELAYS":       "app-a=https://r",
		"PUSH_FCM_RELAY_TOKENS": "app-a=segredo-do-relay,=outro-segredo",
	}).Validate()
	if err == nil {
		t.Fatal("esperava erro")
	}
	if strings.Contains(err.Error(), "segredo") {
		t.Fatalf("o erro expôs o token: %v", err)
	}
}

// TestValidateDefaults mantém os padrões do worker e os erros de banco e prévia.
func TestValidateDefaults(t *testing.T) {
	c := loaded(map[string]string{"PUSH_FCM_CREDENTIALS": "/a.json"})
	if err := c.Validate(); err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	if c.PushWorkers != 1 || c.PushBatchSize != 50 || c.PushMaxAttempts != 8 || c.PushHealthPort != 9473 {
		t.Fatalf("padrões não aplicados: %+v", c)
	}
	c.DatabaseURL = ""
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Fatalf("esperava erro de DATABASE_URL, obtive %v", err)
	}
	c.DatabaseURL = "postgres://localhost/papo"
	c.PushPreview = "outro"
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "PUSH_PREVIEW") {
		t.Fatalf("esperava erro de PUSH_PREVIEW, obtive %v", err)
	}
}

// TestResolveApps verifica o app_id de cada credencial (lido do arquivo), os
// relays, e os erros de leitura, de project_id e de app repetido.
func TestResolveApps(t *testing.T) {
	projects := map[string]string{"/a.json": "projeto-a", "/b.json": "projeto-b", "/ruim.json": "com espaço"}
	read := func(file string) (string, error) {
		id, ok := projects[file]
		if !ok {
			return "", errors.New("arquivo ausente")
		}
		return id, nil
	}

	c := loaded(map[string]string{
		"PUSH_FCM_CREDENTIALS":  "/a.json,/b.json",
		"PUSH_FCM_RELAYS":       "projeto-c=https://r",
		"PUSH_FCM_RELAY_TOKENS": "projeto-c=t",
	})
	apps, err := c.ResolveApps(read)
	if err != nil {
		t.Fatalf("erro inesperado: %v", err)
	}
	want := []AppConfig{
		{App: App{Provider: "fcm", AppID: "projeto-a"}, Credentials: "/a.json"},
		{App: App{Provider: "fcm", AppID: "projeto-b"}, Credentials: "/b.json"},
		{App: App{Provider: "fcm", AppID: "projeto-c"}, RelayURL: "https://r", RelayToken: "t"},
	}
	if !reflect.DeepEqual(apps, want) {
		t.Fatalf("apps = %+v, esperado %+v", apps, want)
	}
	if apps[0].IsRelay() || !apps[2].IsRelay() {
		t.Fatal("IsRelay errado")
	}

	errCases := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{"arquivo ilegível", map[string]string{"PUSH_FCM_CREDENTIALS": "/x.json"}, "arquivo ausente"},
		{"project_id inválido", map[string]string{"PUSH_FCM_CREDENTIALS": "/ruim.json"}, "project_id inválido"},
		{"mesmo projeto duas vezes", map[string]string{"PUSH_FCM_CREDENTIALS": "/a.json,/a.json"}, "duas vezes: fcm/projeto-a"},
		{
			"credencial e relay do mesmo projeto",
			map[string]string{
				"PUSH_FCM_CREDENTIALS":  "/a.json",
				"PUSH_FCM_RELAYS":       "projeto-a=https://r",
				"PUSH_FCM_RELAY_TOKENS": "projeto-a=t",
			},
			"duas vezes: fcm/projeto-a",
		},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loaded(tc.env).ResolveApps(read)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("erro = %v, esperado conter %q", err, tc.wantErr)
			}
		})
	}
}

// TestServiceAccountProjectID lê o project_id de um service account e nunca
// devolve o conteúdo do arquivo num erro.
func TestServiceAccountProjectID(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	ok := write("ok.json", `{"type":"service_account","project_id":"papo-teste","private_key":"CHAVE"}`)
	if id, err := ServiceAccountProjectID(ok); err != nil || id != "papo-teste" {
		t.Fatalf("ServiceAccountProjectID = %q, %v; esperado papo-teste", id, err)
	}

	cases := []struct {
		name    string
		path    string
		wantErr string
	}{
		{"sem project_id", write("sem.json", `{"private_key":"CHAVE"}`), "sem project_id"},
		{"JSON inválido", write("ruim.json", `{"private_key":"CHAVE"`), "não é um JSON válido"},
		{"arquivo ausente", filepath.Join(dir, "nao-existe.json"), "falha ao ler"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ServiceAccountProjectID(tc.path)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("erro = %v, esperado conter %q", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), "CHAVE") {
				t.Fatalf("o erro expôs o conteúdo do arquivo: %v", err)
			}
		})
	}
}

// TestAppString formata o app para logs.
func TestAppString(t *testing.T) {
	if got := (App{Provider: "fcm", AppID: "papo"}).String(); got != "fcm/papo" {
		t.Fatalf("String() = %q", got)
	}
}
