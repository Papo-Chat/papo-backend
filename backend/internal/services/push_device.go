package services

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"papo/internal/config"
	"papo/internal/models"
	"papo/internal/storage"
)

const (
	maxPushTokenLength   = 1024
	maxPushDeviceNameLen = 32
)

// pushAppIDRe é o formato aceito de app_id (no FCM, o ID do projeto Firebase),
// o mesmo que o papo-push aceita nas credenciais.
var pushAppIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

var (
	ErrPushTokenInvalid      = errors.New("token de push inválido")
	ErrPushPlatformInvalid   = errors.New("plataforma inválida")
	ErrPushDataOnlyInvalid   = errors.New("push só com dados exige Android")
	ErrPushDeviceNameInvalid = errors.New("nome do dispositivo inválido")
	ErrPushAppIDInvalid      = errors.New("app_id de push inválido")
	ErrPushDeviceNotFound    = errors.New("dispositivo não encontrado")
	// ErrPushAppUnsupported indica que o servidor não tem credencial de push
	// para o app (provider + app_id), ou que o push está desligado: este
	// servidor não consegue enviar push a esse dispositivo.
	ErrPushAppUnsupported = errors.New("app de push não suportado")
)

// PushAppUnsupportedError é o ErrPushAppUnsupported com os apps que o servidor
// aceita ("provider/app_id"), para o cliente saber o que falta.
type PushAppUnsupportedError struct {
	Accepted []string
}

func (e *PushAppUnsupportedError) Error() string {
	return ErrPushAppUnsupported.Error()
}

// Is faz errors.Is(err, ErrPushAppUnsupported) valer para este erro.
func (e *PushAppUnsupportedError) Is(target error) bool {
	return target == ErrPushAppUnsupported
}

// RegisterPushDevice registra (upsert) o dispositivo do usuário para push.
// userID é o usuário autenticado (nunca vem do cliente). provider vazio vale
// "fcm"; appID é o app que gerou o token (no FCM, o ID do projeto Firebase) e
// precisa estar entre os apps que o papo-push publicou em push_apps, com o
// push ligado (USE_FCM_RELAY).
func RegisterPushDevice(ctx context.Context, userID, token, platform, provider, appID, deviceName string, dataOnly bool) (models.PushDevice, error) {
	token = strings.TrimSpace(token)
	if token == "" || len(token) > maxPushTokenLength {
		return models.PushDevice{}, ErrPushTokenInvalid
	}
	switch platform {
	case "android", "ios":
		// ok
	default:
		return models.PushDevice{}, ErrPushPlatformInvalid
	}
	if dataOnly && platform != "android" {
		return models.PushDevice{}, ErrPushDataOnlyInvalid
	}
	deviceName = strings.TrimSpace(deviceName)
	if len(deviceName) > maxPushDeviceNameLen {
		return models.PushDevice{}, ErrPushDeviceNameInvalid
	}
	if provider == "" {
		provider = "fcm"
	}
	appID = strings.TrimSpace(appID)
	if !pushAppIDRe.MatchString(appID) {
		return models.PushDevice{}, ErrPushAppIDInvalid
	}
	accepted, err := acceptedPushApps(ctx)
	if err != nil {
		return models.PushDevice{}, err
	}
	if !slices.Contains(accepted, provider+"/"+appID) {
		return models.PushDevice{}, &PushAppUnsupportedError{Accepted: accepted}
	}

	return storage.UpsertPushDevice(ctx, userID, token, platform, provider, appID, deviceName, dataOnly)
}

// acceptedPushApps lista os apps ("provider/app_id") cujos dispositivos o
// servidor aceita: os de push_apps, ou nenhum com o push desligado (a tabela
// pode ter ficado de quando o papo-push rodava).
func acceptedPushApps(ctx context.Context) ([]string, error) {
	if !config.LoadConfig().UseFCMRelay {
		return []string{}, nil
	}
	return storage.ListPushApps(ctx)
}

// RemovePushDevice remove o dispositivo do usuário por token.
// Retorna ErrPushDeviceNotFound quando o token não existe para o usuário.
func RemovePushDevice(ctx context.Context, userID, token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return ErrPushTokenInvalid
	}

	affected, err := storage.DeletePushDevice(ctx, userID, token)
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrPushDeviceNotFound
	}

	return nil
}

// ListEnabledPushDevices lista os dispositivos ativos do usuário.
func ListEnabledPushDevices(ctx context.Context, userID string) ([]models.PushDevice, error) {
	return storage.ListEnabledPushDevices(ctx, userID)
}

// DisablePushDeviceByToken desativa o dispositivo pelo token (chamado pelo
// papo-push ao detectar token inválido no FCM/relay).
func DisablePushDeviceByToken(ctx context.Context, token string) error {
	_, err := storage.DisablePushDeviceByToken(ctx, token)
	return err
}
