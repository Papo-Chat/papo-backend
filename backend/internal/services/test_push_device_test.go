package services

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"papo/internal/storage"
)

// setPushApps troca push_apps pelos apps dados ("provider", "app_id"), como o
// papo-push faz ao iniciar, e limpa a tabela ao fim do teste.
func setPushApps(t *testing.T, apps ...[2]string) {
	t.Helper()
	db := storage.GetDB()
	if _, err := db.ExecContext(testCtx(), "DELETE FROM push_apps"); err != nil {
		t.Fatalf("falha ao limpar push_apps: %v", err)
	}
	for _, a := range apps {
		if _, err := db.ExecContext(testCtx(),
			"INSERT INTO push_apps (provider, app_id) VALUES ($1, $2)", a[0], a[1]); err != nil {
			t.Fatalf("falha ao gravar push_apps: %v", err)
		}
	}
	t.Cleanup(func() { _, _ = db.ExecContext(testCtx(), "DELETE FROM push_apps") })
}

// TestRegisterPushDeviceValidatesAppID garante que o app_id é obrigatório e
// segue o formato, antes de consultar os apps aceitos.
func TestRegisterPushDeviceValidatesAppID(t *testing.T) {
	t.Setenv("USE_FCM_RELAY", "true")
	setPushApps(t, [2]string{"fcm", "papo-a"})
	for _, appID := range []string{"", "  ", "com espaço", "-papo", "papo/a", strings.Repeat("a", 129)} {
		_, err := RegisterPushDevice(testCtx(), testActorID(), "tok-"+randHex(6), "android", "fcm", appID, "Pixel", false)
		if !errors.Is(err, ErrPushAppIDInvalid) {
			t.Fatalf("app_id %q: erro %v, esperado ErrPushAppIDInvalid", appID, err)
		}
	}
}

// TestRegisterPushDeviceAppsReadFailure garante que uma falha ao ler os apps
// aceitos vira erro e não registra nada (não é tratada como app recusado).
func TestRegisterPushDeviceAppsReadFailure(t *testing.T) {
	t.Setenv("USE_FCM_RELAY", "true")
	setPushApps(t, [2]string{"fcm", "papo-a"})
	ctx, cancel := context.WithCancel(testCtx())
	cancel()
	_, err := RegisterPushDevice(ctx, testActorID(), "tok-"+randHex(6), "android", "fcm", "papo-a", "Pixel", false)
	if err == nil || errors.Is(err, ErrPushAppUnsupported) {
		t.Fatalf("erro = %v, esperado falha da consulta", err)
	}
}

// TestRegisterPushDeviceAcceptsPublishedApps cobre o aceite pelo par provider
// + app_id de push_apps, com provider vazio valendo "fcm".
func TestRegisterPushDeviceAcceptsPublishedApps(t *testing.T) {
	t.Setenv("USE_FCM_RELAY", "true")
	setPushApps(t, [2]string{"fcm", "papo-a"}, [2]string{"fcm", "papo-b"})

	for _, provider := range []string{"fcm", ""} {
		device, err := RegisterPushDevice(testCtx(), testActorID(), "tok-"+randHex(6), "android",
			provider, " papo-b ", "Pixel", false)
		if err != nil {
			t.Fatalf("provider %q: erro inesperado %v", provider, err)
		}
		if device.Provider != "fcm" || device.AppID != "papo-b" {
			t.Fatalf("provider %q: gravou %s/%s, esperado fcm/papo-b", provider, device.Provider, device.AppID)
		}
	}
	long := strings.Repeat("a", 128)
	setPushApps(t, [2]string{"fcm", long})
	if _, err := RegisterPushDevice(testCtx(), testActorID(), "tok-"+randHex(6), "ios", "fcm", long, "", false); err != nil {
		t.Fatalf("app_id de 128 caracteres: erro inesperado %v", err)
	}
}

// TestRegisterPushDeviceRejectsUnsupportedApp garante o erro com a lista dos
// apps aceitos para um app fora de push_apps, outro provider, ou push desligado.
func TestRegisterPushDeviceRejectsUnsupportedApp(t *testing.T) {
	setPushApps(t, [2]string{"fcm", "papo-a"})
	cases := []struct {
		name         string
		pushEnabled  string
		provider     string
		appID        string
		wantAccepted []string
	}{
		{"app fora da lista", "true", "fcm", "papo-x", []string{"fcm/papo-a"}},
		{"mesmo app_id em outro provider", "true", "apns", "papo-a", []string{"fcm/papo-a"}},
		{"maiúsculas diferem", "true", "fcm", "Papo-A", []string{"fcm/papo-a"}},
		{"push desligado ignora a tabela", "false", "fcm", "papo-a", []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USE_FCM_RELAY", tc.pushEnabled)
			_, err := RegisterPushDevice(testCtx(), testActorID(), "tok-"+randHex(6), "android",
				tc.provider, tc.appID, "Pixel", false)
			if !errors.Is(err, ErrPushAppUnsupported) {
				t.Fatalf("erro %v, esperado ErrPushAppUnsupported", err)
			}
			var unsupported *PushAppUnsupportedError
			if !errors.As(err, &unsupported) || !reflect.DeepEqual(unsupported.Accepted, tc.wantAccepted) {
				t.Fatalf("apps aceitos = %+v, esperado %v", unsupported, tc.wantAccepted)
			}
			if err.Error() != ErrPushAppUnsupported.Error() {
				t.Fatalf("Error() = %q", err.Error())
			}
		})
	}
}
