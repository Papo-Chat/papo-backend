package storage

import (
	"context"
	"reflect"
	"testing"
)

// setTestPushApps troca push_apps pelos apps dados ("provider", "app_id") e
// limpa a tabela ao fim do teste.
func setTestPushApps(t *testing.T, apps ...[2]string) {
	t.Helper()
	if _, err := GetDB().ExecContext(testCtx(), "DELETE FROM push_apps"); err != nil {
		t.Fatalf("falha ao limpar push_apps: %v", err)
	}
	for _, a := range apps {
		if _, err := GetDB().ExecContext(testCtx(),
			"INSERT INTO push_apps (provider, app_id) VALUES ($1, $2)", a[0], a[1]); err != nil {
			t.Fatalf("falha ao gravar push_apps: %v", err)
		}
	}
	t.Cleanup(func() { _, _ = GetDB().ExecContext(testCtx(), "DELETE FROM push_apps") })
}

// TestUpsertPushDeviceStoresAppID verifica que o registro grava o app e que o
// mesmo token registrado de novo troca o dono, o app e o nome, e reabilita o
// dispositivo.
func TestUpsertPushDeviceStoresAppID(t *testing.T) {
	ana, bia := newTestUser(t), newTestUser(t)
	token := "tok-" + randHex(8)

	device, err := UpsertPushDevice(testCtx(), ana.ID, token, "android", "fcm", "papo-a", "Pixel", true)
	if err != nil {
		t.Fatalf("falha em UpsertPushDevice: %v", err)
	}
	if device.UserID != ana.ID || device.Provider != "fcm" || device.AppID != "papo-a" || !device.DataOnly || !device.Enabled {
		t.Fatalf("dispositivo gravado = %+v", device)
	}
	if _, err := DisablePushDeviceByToken(testCtx(), token); err != nil {
		t.Fatalf("falha em DisablePushDeviceByToken: %v", err)
	}

	device, err = UpsertPushDevice(testCtx(), bia.ID, token, "ios", "fcm", "papo-b", "iPhone", false)
	if err != nil {
		t.Fatalf("falha no segundo UpsertPushDevice: %v", err)
	}
	if device.UserID != bia.ID || device.Platform != "ios" || device.AppID != "papo-b" || device.DataOnly || !device.Enabled ||
		device.DeviceName == nil || *device.DeviceName != "iPhone" {
		t.Fatalf("dispositivo atualizado = %+v", device)
	}

	listed, err := ListEnabledPushDevices(testCtx(), bia.ID)
	if err != nil {
		t.Fatalf("falha em ListEnabledPushDevices: %v", err)
	}
	if len(listed) != 1 || listed[0].Token != token || listed[0].AppID != "papo-b" {
		t.Fatalf("dispositivos de bia = %+v", listed)
	}
	if listed, _ := ListEnabledPushDevices(testCtx(), ana.ID); len(listed) != 0 {
		t.Fatalf("ana não deveria ter dispositivos: %+v", listed)
	}

	if n, err := DeletePushDevice(testCtx(), bia.ID, token); err != nil || n != 1 {
		t.Fatalf("DeletePushDevice = %d, %v; esperado 1", n, err)
	}
}

// TestListPushApps verifica a lista de apps aceitos, como "provider/app_id"
// em ordem, e a lista vazia.
func TestListPushApps(t *testing.T) {
	setTestPushApps(t)
	apps, err := ListPushApps(testCtx())
	if err != nil {
		t.Fatalf("falha em ListPushApps: %v", err)
	}
	if len(apps) != 0 {
		t.Fatalf("esperava nenhum app, obtive %v", apps)
	}

	setTestPushApps(t, [2]string{"fcm", "papo-b"}, [2]string{"apns", "papo-c"}, [2]string{"fcm", "papo-a"})
	apps, err = ListPushApps(testCtx())
	if err != nil {
		t.Fatalf("falha em ListPushApps: %v", err)
	}
	if want := []string{"apns/papo-c", "fcm/papo-a", "fcm/papo-b"}; !reflect.DeepEqual(apps, want) {
		t.Fatalf("apps = %v, esperado %v", apps, want)
	}
}

// TestListPushAppsCanceledContext verifica que a falha da consulta vira erro.
func TestListPushAppsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(testCtx())
	cancel()
	if _, err := ListPushApps(ctx); err == nil {
		t.Fatal("esperava erro com o contexto cancelado")
	}
}
