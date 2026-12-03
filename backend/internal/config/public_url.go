package config

import (
	"errors"
	"strconv"
	"strings"
)

// ErrInvalidPublicURL indica um PUBLIC_URL fora da forma aceita.
var ErrInvalidPublicURL = errors.New("PUBLIC_URL inválida: use http(s)://host[:porta][/prefixo], sem usuário, query ou fragmento")

// NormalizePublicURL valida e normaliza o endereço público da API do mesmo
// jeito que o app normaliza o endereço digitado ao adicionar um servidor:
// esquema e host em minúsculas, sem a porta padrão do esquema e sem barra no
// fim. O app reconhece a conta de um push comparando esse texto com o
// endereço que guardou, então as duas normalizações precisam coincidir.
// Vazio continua vazio (recurso desligado).
func NormalizePublicURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	schemeEnd := strings.Index(raw, "://")
	if schemeEnd < 0 {
		return "", ErrInvalidPublicURL
	}
	scheme := strings.ToLower(raw[:schemeEnd])
	if scheme != "http" && scheme != "https" {
		return "", ErrInvalidPublicURL
	}
	rest := raw[schemeEnd+3:]
	if strings.ContainsAny(rest, "?#@") {
		return "", ErrInvalidPublicURL
	}
	authority, path := rest, ""
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		authority, path = rest[:slash], rest[slash:]
	}

	var host, portText string
	hasPort := false
	if strings.HasPrefix(authority, "[") {
		closing := strings.IndexByte(authority, ']')
		if closing < 0 {
			return "", ErrInvalidPublicURL
		}
		host = strings.ToLower(authority[:closing+1])
		after := authority[closing+1:]
		switch {
		case after == "":
		case strings.HasPrefix(after, ":"):
			portText, hasPort = after[1:], true
		default:
			return "", ErrInvalidPublicURL
		}
		inner := host[1 : len(host)-1]
		if inner == "" || strings.Trim(inner, "0123456789abcdef:.") != "" {
			return "", ErrInvalidPublicURL
		}
	} else {
		host = authority
		if colon := strings.LastIndexByte(authority, ':'); colon >= 0 {
			host, portText, hasPort = authority[:colon], authority[colon+1:], true
		}
		host = strings.ToLower(host)
		if host == "" || strings.Trim(host, "abcdefghijklmnopqrstuvwxyz0123456789.-") != "" ||
			strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") ||
			strings.HasPrefix(host, "-") || strings.HasSuffix(host, "-") {
			return "", ErrInvalidPublicURL
		}
	}

	port := ""
	if hasPort {
		if portText == "" || len(portText) > 5 || strings.Trim(portText, "0123456789") != "" {
			return "", ErrInvalidPublicURL
		}
		n, err := strconv.Atoi(portText)
		if err != nil || n < 1 || n > 65535 {
			return "", ErrInvalidPublicURL
		}
		if !(scheme == "https" && n == 443) && !(scheme == "http" && n == 80) {
			port = ":" + strconv.Itoa(n)
		}
	}

	path = strings.TrimRight(path, "/")
	if strings.ContainsAny(path, " \t\r\n") || strings.Contains(path, "//") {
		return "", ErrInvalidPublicURL
	}
	return scheme + "://" + host + port + path, nil
}
