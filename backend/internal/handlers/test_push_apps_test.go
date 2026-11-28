package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"papo/internal/storage"
)

// testPushAppID é o app de push aceito nos testes (no FCM, um ID de projeto Firebase).
const testPushAppID = "papo-teste"

// enablePushApp liga o push (USE_FCM_RELAY) e grava em push_apps o app de
// teste, como o papo-push faz ao iniciar. A tabela é limpa ao fim do teste.
func enablePushApp(t *testing.T) {
	t.Helper()
	t.Setenv("USE_FCM_RELAY", "true")
	setPushApps(t, testPushAppID)
}

// setPushApps troca push_apps pelos app_id dados, todos do provider "fcm".
func setPushApps(t *testing.T, appIDs ...string) {
	t.Helper()
	db := storage.GetDB()
	if _, err := db.ExecContext(context.Background(), "DELETE FROM push_apps"); err != nil {
		t.Fatalf("falha ao limpar push_apps: %v", err)
	}
	for _, appID := range appIDs {
		if _, err := db.ExecContext(context.Background(),
			"INSERT INTO push_apps (provider, app_id) VALUES ('fcm', $1)", appID); err != nil {
			t.Fatalf("falha ao gravar push_apps: %v", err)
		}
	}
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DELETE FROM push_apps") })
}

// TestRegisterPushDeviceApps verifica o aceite do registro pelo app (provider +
// app_id) que o papo-push publicou, e os 400 de app_id ausente e de app que o
// servidor não atende, com a lista dos apps aceitos.
func TestRegisterPushDeviceApps(t *testing.T) {
	cases := []struct {
		name        string
		pushEnabled string
		apps        []string // push_apps
		provider    string   // vazio = campo ausente
		appID       string   // vazio = campo ausente
		wantStatus  int
		wantType    string
		wantTitle   string
		wantDetail  string
	}{
		{"app aceito", "true", []string{"papo-teste"}, "fcm", "papo-teste", http.StatusNoContent, "", "", ""},
		{"provider ausente vale fcm", "true", []string{"papo-teste"}, "", "papo-teste", http.StatusNoContent, "", "", ""},
		{"segundo app aceito", "true", []string{"papo-teste", "papo-fork"}, "fcm", "papo-fork", http.StatusNoContent, "", "", ""},
		{
			"app_id ausente", "true", []string{"papo-teste"}, "fcm", "", http.StatusBadRequest,
			"invalid-param", "Parâmetro inválido", "campo 'app_id' é obrigatório (no FCM, o ID do projeto Firebase do app)",
		},
		{
			"app fora da lista", "true", []string{"papo-teste", "papo-fork"}, "fcm", "outro-app", http.StatusBadRequest,
			"push-app-unsupported", "App de push não suportado",
			"este servidor só envia push aos apps: fcm/papo-fork, fcm/papo-teste",
		},
		{
			"outro provider", "true", []string{"papo-teste"}, "apns", "papo-teste", http.StatusBadRequest,
			"push-app-unsupported", "App de push não suportado", "este servidor só envia push aos apps: fcm/papo-teste",
		},
		{
			"push desligado", "false", []string{"papo-teste"}, "fcm", "papo-teste", http.StatusBadRequest,
			"push-app-unsupported", "App de push não suportado", "este servidor não envia push a nenhum app",
		},
		{
			"nenhum app publicado", "true", nil, "fcm", "papo-teste", http.StatusBadRequest,
			"push-app-unsupported", "App de push não suportado", "este servidor não envia push a nenhum app",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USE_FCM_RELAY", tc.pushEnabled)
			setPushApps(t, tc.apps...)
			e := newApp()
			userID, authToken := registerAndLogin(t, e)

			body := map[string]string{"token": "tok-" + randHex(6), "platform": "android"}
			if tc.provider != "" {
				body["provider"] = tc.provider
			}
			if tc.appID != "" {
				body["app_id"] = tc.appID
			}
			payload, _ := json.Marshal(body)
			rec := do(t, e, http.MethodPut, "/users/me/push-device", payload, authCookie(authToken))

			devices, err := storage.ListEnabledPushDevices(context.Background(), userID)
			if err != nil {
				t.Fatalf("falha ao listar dispositivos: %v", err)
			}

			if tc.wantStatus == http.StatusBadRequest {
				assertProblem(t, rec, http.StatusBadRequest, tc.wantType, tc.wantTitle, tc.wantDetail)
				if len(devices) != 0 {
					t.Fatalf("dispositivo não deveria ser gravado, obtive %d", len(devices))
				}
				return
			}
			if rec.Code != http.StatusNoContent {
				t.Fatalf("esperava 204, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
			}
			if len(devices) != 1 || devices[0].Provider != "fcm" || devices[0].AppID != tc.appID {
				t.Fatalf("esperava 1 dispositivo fcm/%s, obtive %+v", tc.appID, devices)
			}
		})
	}
}

// TestRemovePushDeviceIgnoresApp verifica que o DELETE não valida o app: um
// dispositivo de um app que saiu da configuração ainda pode ser removido.
func TestRemovePushDeviceIgnoresApp(t *testing.T) {
	enablePushApp(t)
	e := newApp()
	userID, authToken := registerAndLogin(t, e)

	registerBody, _ := json.Marshal(map[string]string{"token": "tok-antigo", "platform": "android", "app_id": testPushAppID})
	rec := do(t, e, http.MethodPut, "/users/me/push-device", registerBody, authCookie(authToken))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("registro: esperava 204, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
	}

	setPushApps(t)
	t.Setenv("USE_FCM_RELAY", "false")
	removeBody, _ := json.Marshal(map[string]string{"token": "tok-antigo", "app_id": "outro-app"})
	rec = do(t, e, http.MethodDelete, "/users/me/push-device", removeBody, authCookie(authToken))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("remoção: esperava 204, obtive %d (corpo: %s)", rec.Code, rec.Body.String())
	}
	devices, err := storage.ListEnabledPushDevices(context.Background(), userID)
	if err != nil {
		t.Fatalf("falha ao listar dispositivos: %v", err)
	}
	if len(devices) != 0 {
		t.Fatalf("esperava 0 dispositivos após remoção, obtive %d", len(devices))
	}
}
