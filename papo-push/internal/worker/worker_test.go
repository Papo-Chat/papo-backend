package worker

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"papo/push/internal/config"
	"papo/push/internal/delivery"
	"papo/push/internal/store"
)

const testPayload = `{"type":"message","message_id":"m1","channel_id":"c1","author":"Ana","preview":"oi"}`

// fakeStore registra as operações do worker sobre a outbox e os dispositivos.
type fakeStore struct {
	mu        sync.Mutex
	devices   []store.PushDevice
	completed []string
	resched   []reschedule
	merged    []string
	disabled  []string
}

type reschedule struct {
	JobID    string
	Attempts int
}

func (f *fakeStore) ClaimDueJobs(context.Context, int) ([]store.PushJob, error) { return nil, nil }

func (f *fakeStore) ListEnabledPushDevices(context.Context, string) ([]store.PushDevice, error) {
	return f.devices, nil
}

func (f *fakeStore) CompletePushJob(_ context.Context, jobID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.completed = append(f.completed, jobID)
	return nil
}

func (f *fakeStore) ReschedulePushJob(_ context.Context, jobID string, attempts int, _ time.Time, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resched = append(f.resched, reschedule{jobID, attempts})
	return nil
}

func (f *fakeStore) MergeDeliveredTokens(_ context.Context, _ string, tokens []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.merged = append(f.merged, tokens...)
	return nil
}

func (f *fakeStore) DisablePushDeviceByToken(_ context.Context, token string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.disabled = append(f.disabled, token)
	return 1, nil
}

// fakeDelivery responde por token (padrão: sent) e guarda os tokens recebidos.
type fakeDelivery struct {
	status   map[string]delivery.Status
	err      error
	calls    [][]string
	messages []delivery.Message
}

func (f *fakeDelivery) Send(_ context.Context, msg delivery.Message, targets []delivery.Target) (delivery.Result, error) {
	if f.err != nil {
		// Falha total do envio (ex.: relay fora do ar): nada foi entregue.
		return delivery.Result{}, f.err
	}
	tokens := make([]string, 0, len(targets))
	results := make([]delivery.TargetResult, 0, len(targets))
	for _, tg := range targets {
		tokens = append(tokens, tg.Token)
		status, ok := f.status[tg.Token]
		if !ok {
			status = delivery.StatusSent
		}
		results = append(results, delivery.TargetResult{Token: tg.Token, Status: status})
	}
	f.calls = append(f.calls, tokens)
	f.messages = append(f.messages, msg)
	return delivery.NewTestResult(results...), nil
}

func (f *fakeDelivery) sent() []string {
	var all []string
	for _, c := range f.calls {
		all = append(all, c...)
	}
	return all
}

// device é um dispositivo FCM ativo do app appID.
func device(token, appID string) store.PushDevice {
	return store.PushDevice{Token: token, Platform: "android", Provider: "fcm", AppID: appID, Enabled: true}
}

// newTestWorker cria um worker com uma entrega FCM por app_id.
func newTestWorker(s *fakeStore, byAppID map[string]delivery.Delivery) *Worker {
	cfg := &config.Config{PushMaxAttempts: 8, PushPreview: "full"}
	d := make(map[config.App]delivery.Delivery, len(byAppID))
	for appID, del := range byAppID {
		d[config.App{Provider: config.FCMProvider, AppID: appID}] = del
	}
	return New(cfg, s, d)
}

func job(delivered ...string) store.PushJob {
	return store.PushJob{ID: "job1", UserID: "u1", Payload: testPayload, DeliveredTokens: delivered}
}

func sorted(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// TestProcessJobRoutesByApp: a entrega de cada app recebe só os seus dispositivos.
func TestProcessJobRoutesByApp(t *testing.T) {
	s := &fakeStore{devices: []store.PushDevice{
		device("a1", "papo-oficial"), device("b1", "papo-fork"), device("a2", "papo-oficial"),
	}}
	fcm, fork := &fakeDelivery{}, &fakeDelivery{}
	w := newTestWorker(s, map[string]delivery.Delivery{"papo-oficial": fcm, "papo-fork": fork})

	if err := w.processJob(context.Background(), job()); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	if got := fcm.sent(); !reflect.DeepEqual(got, []string{"a1", "a2"}) {
		t.Errorf("fcm recebeu %v, esperado [a1 a2]", got)
	}
	if got := fork.sent(); !reflect.DeepEqual(got, []string{"b1"}) {
		t.Errorf("papo-fork recebeu %v, esperado [b1]", got)
	}
	if !reflect.DeepEqual(s.completed, []string{"job1"}) || len(s.resched) != 0 {
		t.Errorf("job deveria ser concluído: completed=%v resched=%v", s.completed, s.resched)
	}
	if got := sorted(s.merged); !reflect.DeepEqual(got, []string{"a1", "a2", "b1"}) {
		t.Errorf("tokens entregues = %v", got)
	}
}

// O mesmo app pode ter versões que exibem a notificação e versões que
// deixam o Android exibir. Cada lote recebe só o formato que pediu.
func TestProcessJobSeparatesDataOnly(t *testing.T) {
	d := device("novo", "papo")
	d.DataOnly = true
	s := &fakeStore{devices: []store.PushDevice{device("a", "papo"), d, device("b", "papo")}}
	fcm := &fakeDelivery{}
	w := newTestWorker(s, map[string]delivery.Delivery{"papo": fcm})
	if err := w.processJob(context.Background(), job()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fcm.calls, [][]string{{"a", "b"}, {"novo"}}) {
		t.Fatalf("lotes inesperados: %v", fcm.calls)
	}
	normal, data := fcm.messages[0], fcm.messages[1]
	if normal.DataOnly || normal.Body != "Ana: oi" || normal.Tag != "papo:c1:m1" || normal.Data["preview"] != "" {
		t.Fatalf("notificação alterada: %+v", normal)
	}
	if !data.DataOnly || data.Data["preview"] != "oi" || data.Title != "" || data.Body != "" || data.Tag != "" {
		t.Fatalf("push só com dados: %+v", data)
	}
}

// TestProcessJobSkipsUnknownApp: app sem credencial é ignorado,
// sem falha nem retry.
func TestProcessJobSkipsUnknownApp(t *testing.T) {
	s := &fakeStore{devices: []store.PushDevice{device("a1", "papo-oficial"), device("x1", "outro-app")}}
	fcm := &fakeDelivery{}
	w := newTestWorker(s, map[string]delivery.Delivery{"papo-oficial": fcm})

	if err := w.processJob(context.Background(), job()); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	if got := fcm.sent(); !reflect.DeepEqual(got, []string{"a1"}) {
		t.Errorf("fcm recebeu %v, esperado [a1]", got)
	}
	if len(s.completed) != 1 || len(s.resched) != 0 {
		t.Errorf("esperava job concluído sem retry: completed=%v resched=%v", s.completed, s.resched)
	}
}

// TestProcessJobOnlyUnknownApps: sem nenhum dispositivo entregável o job
// é concluído sem enviar nada.
func TestProcessJobOnlyUnknownApps(t *testing.T) {
	s := &fakeStore{devices: []store.PushDevice{device("x1", "outro-app")}}
	fcm := &fakeDelivery{}
	w := newTestWorker(s, map[string]delivery.Delivery{"papo-oficial": fcm})

	if err := w.processJob(context.Background(), job()); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	if len(fcm.calls) != 0 {
		t.Errorf("não deveria enviar: %v", fcm.calls)
	}
	if len(s.completed) != 1 || len(s.resched) != 0 {
		t.Errorf("esperava job concluído: completed=%v resched=%v", s.completed, s.resched)
	}
}

// TestProcessJobMatchesProviderAndAppID: o app é o par provider + app_id; o
// mesmo app_id em outro provider, ou sem app_id, não vai pela entrega do FCM.
func TestProcessJobMatchesProviderAndAppID(t *testing.T) {
	otherProvider := device("b1", "papo-oficial")
	otherProvider.Provider = "apns"
	s := &fakeStore{devices: []store.PushDevice{device("a1", "papo-oficial"), otherProvider, device("c1", "")}}
	fcm := &fakeDelivery{}
	w := newTestWorker(s, map[string]delivery.Delivery{"papo-oficial": fcm})

	if err := w.processJob(context.Background(), job()); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	if len(fcm.calls) != 1 || !reflect.DeepEqual(fcm.calls[0], []string{"a1"}) {
		t.Errorf("fcm recebeu %v, esperado uma chamada com [a1]", fcm.calls)
	}
	if len(s.completed) != 1 || len(s.resched) != 0 {
		t.Errorf("esperava job concluído: completed=%v resched=%v", s.completed, s.resched)
	}
}

// TestProcessJobRetryableInOneGroup: falha retryable em um grupo mantém o job
// em retry; o grupo entregue é registrado e não é reenviado.
func TestProcessJobRetryableInOneGroup(t *testing.T) {
	s := &fakeStore{devices: []store.PushDevice{device("a1", "papo-oficial"), device("b1", "papo-fork")}}
	fcm := &fakeDelivery{}
	fork := &fakeDelivery{status: map[string]delivery.Status{"b1": delivery.StatusRetryableError}}
	w := newTestWorker(s, map[string]delivery.Delivery{"papo-oficial": fcm, "papo-fork": fork})

	if err := w.processJob(context.Background(), job()); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	if len(s.completed) != 0 || !reflect.DeepEqual(s.resched, []reschedule{{"job1", 1}}) {
		t.Fatalf("esperava reagendar: completed=%v resched=%v", s.completed, s.resched)
	}
	if !reflect.DeepEqual(s.merged, []string{"a1"}) {
		t.Fatalf("tokens entregues = %v, esperado [a1]", s.merged)
	}

	// Retry: a1 já está em delivered_tokens, só b1 é reenviado.
	fcm.calls, fork.calls = nil, nil
	fork.status = nil
	s.completed, s.resched = nil, nil
	if err := w.processJob(context.Background(), job("a1")); err != nil {
		t.Fatalf("processJob (retry): %v", err)
	}
	if len(fcm.calls) != 0 {
		t.Errorf("fcm não deveria receber de novo: %v", fcm.calls)
	}
	if !reflect.DeepEqual(fork.sent(), []string{"b1"}) {
		t.Errorf("papo-fork recebeu %v, esperado [b1]", fork.sent())
	}
	if len(s.completed) != 1 || len(s.resched) != 0 {
		t.Errorf("retry deveria concluir: completed=%v resched=%v", s.completed, s.resched)
	}
}

// TestProcessJobErrorInOneGroupDoesNotStopOthers: erro de envio em um app
// não impede o outro, e o job é reagendado.
func TestProcessJobErrorInOneGroupDoesNotStopOthers(t *testing.T) {
	s := &fakeStore{devices: []store.PushDevice{device("a1", "papo-oficial"), device("b1", "papo-fork")}}
	fcm := &fakeDelivery{err: errors.New("relay fora do ar")}
	fork := &fakeDelivery{}
	w := newTestWorker(s, map[string]delivery.Delivery{"papo-oficial": fcm, "papo-fork": fork})

	if err := w.processJob(context.Background(), job()); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	if !reflect.DeepEqual(fork.sent(), []string{"b1"}) {
		t.Errorf("papo-fork deveria receber b1: %v", fork.sent())
	}
	if len(s.resched) != 1 || len(s.completed) != 0 {
		t.Errorf("esperava reagendar: completed=%v resched=%v", s.completed, s.resched)
	}
	if !reflect.DeepEqual(s.merged, []string{"b1"}) {
		t.Errorf("tokens entregues = %v, esperado [b1]", s.merged)
	}
}

// TestProcessJobInvalidTokenPerGroup: tokens inválidos de cada grupo são
// desativados e não causam retry.
func TestProcessJobInvalidTokenPerGroup(t *testing.T) {
	s := &fakeStore{devices: []store.PushDevice{device("a1", "papo-oficial"), device("b1", "papo-fork")}}
	fcm := &fakeDelivery{status: map[string]delivery.Status{"a1": delivery.StatusInvalidToken}}
	fork := &fakeDelivery{status: map[string]delivery.Status{"b1": delivery.StatusInvalidToken}}
	w := newTestWorker(s, map[string]delivery.Delivery{"papo-oficial": fcm, "papo-fork": fork})

	if err := w.processJob(context.Background(), job()); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	if got := sorted(s.disabled); !reflect.DeepEqual(got, []string{"a1", "b1"}) {
		t.Errorf("tokens desativados = %v, esperado [a1 b1]", got)
	}
	if len(s.completed) != 1 || len(s.resched) != 0 {
		t.Errorf("esperava job concluído: completed=%v resched=%v", s.completed, s.resched)
	}
}

// TestProcessJobNoDevices e TestProcessJobAllDelivered cobrem os retornos
// antecipados que já existiam.
func TestProcessJobNoDevices(t *testing.T) {
	s := &fakeStore{}
	w := newTestWorker(s, map[string]delivery.Delivery{"papo-oficial": &fakeDelivery{}})
	if err := w.processJob(context.Background(), job()); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	if len(s.completed) != 1 {
		t.Errorf("esperava job concluído: %v", s.completed)
	}
}

func TestProcessJobAllDelivered(t *testing.T) {
	s := &fakeStore{devices: []store.PushDevice{device("a1", "papo-oficial")}}
	fcm := &fakeDelivery{}
	w := newTestWorker(s, map[string]delivery.Delivery{"papo-oficial": fcm})
	if err := w.processJob(context.Background(), job("a1")); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	if len(fcm.calls) != 0 || len(s.completed) != 1 {
		t.Errorf("não deveria reenviar: calls=%v completed=%v", fcm.calls, s.completed)
	}
}

// TestProcessJobInvalidPayload: payload ilegível não envia e segue o caminho
// de retry/descarte.
func TestProcessJobInvalidPayload(t *testing.T) {
	s := &fakeStore{devices: []store.PushDevice{device("a1", "papo-oficial")}}
	fcm := &fakeDelivery{}
	w := newTestWorker(s, map[string]delivery.Delivery{"papo-oficial": fcm})
	bad := job()
	bad.Payload = "{"
	if err := w.processJob(context.Background(), bad); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	if len(fcm.calls) != 0 || len(s.resched) != 1 {
		t.Errorf("esperava reagendar sem enviar: calls=%v resched=%v", fcm.calls, s.resched)
	}
}

// TestProcessJobMaxAttemptsDiscards: no limite de tentativas o job é
// descartado mesmo com falha retryable.
func TestProcessJobMaxAttemptsDiscards(t *testing.T) {
	s := &fakeStore{devices: []store.PushDevice{device("a1", "papo-oficial")}}
	fcm := &fakeDelivery{status: map[string]delivery.Status{"a1": delivery.StatusRetryableError}}
	w := newTestWorker(s, map[string]delivery.Delivery{"papo-oficial": fcm})
	last := job()
	last.Attempts = 7
	if err := w.processJob(context.Background(), last); err != nil {
		t.Fatalf("processJob: %v", err)
	}
	if len(s.completed) != 1 || len(s.resched) != 0 {
		t.Errorf("esperava descarte: completed=%v resched=%v", s.completed, s.resched)
	}
}
