[![License: AGPL v3](https://img.shields.io/badge/License-AGPLv3-blue.svg)](https://www.gnu.org/licenses/agpl-3.0)
[![Go Version](https://img.shields.io/badge/Go-1.21%2B-00ADD8?logo=go)](https://go.dev)
[![Release](https://img.shields.io/github/v/release/Papo-Chat/papo-backend)](https://github.com/Papo-Chat/papo-backend/releases)
[![codecov](https://codecov.io/github/Papo-Chat/papo-backend/graph/badge.svg?token=XVOL7MZPNS)](https://codecov.io/github/Papo-Chat/papo-backend)

# Papo — Backend

Backend do Papo: Um chat self-hosted, inspirado no Discord dos primeiros anos: simples, leve e sem microserviços. Um binário Go, um Postgres, um servidor por instância, onde um Administrador ou Dev. Júnior consegue facilmente entender e manter em operação.

## Stack

- **Echo** — HTTP 
- **PGX** — PostgreSQL
- **Gorilla WebSocket** — realtime
- **JWT** + **Bcrypt** — autenticação
- **Goose** — migrations
- **Logrus** — logging
- **Pion** - WebRTC
- **Go Puro** - Sem cgo ou microserviços, binário leve e focado em rodar com o mínimo de recursos possível.

## Roadmap (V1)

- [x] Backend MVP completo (endpoints, websocket, com segurança, testes e performance)
- [x] Event para troca de avatar/nickname
- [x] CORS configurável via vars. (util para rede local/teste)
- [x] Processamento Thumbnail no backend (com oEmbed, Opengraph, segurança reforçada)
- [x] Build e run script sem cgo, binário menor
- [x] Implementar evento user_join quando um novo usuário se registrar (para o frontend conseguir adicionar a lista de usuário).
- [x] Status Ausente/Ocupado (novo field)
- [x] Seek (HTTP206) para attachment de vídeos 
- [x] Adições no User Profile (Descrição, banner), GET /media/:sha_hash e last_read_message
- [x] Batch request para user profiles (POST /users/profile_batch com body com ids dos usuários), retorna o mesmo que profile mas array (máximo 50 usuários)
- [x] Fixar código em single server
- [x] Auditoria/Logs para Admins 
- [x] Crons GC Attachments orfãos/tabela quebrada e limpeza de logs.
- [x] Pin message /POST 
- [x] React Mensagens
- [x] Notificações
- [x] Fortificar Auth (Refresh Token)
- [x] Suporte Cloudflare
- [x] Detecção e moderação de imagens com conteúdo sensível
- [x] Suporte WebRTC (Audio, Video, Transmissão)
- [x] Suporte a Push Notifications (FCM)
- [x] Direct Messages / Block User
- [x] Rich Embeds

### V2:

- [ ] Atualizar Pacotes
- [ ] PUT emojis
- [ ] Função de wipe para mensagens de usuário banido, filtro por banned.
- [ ] Thumbnail de imagens não segura mais fluxo (async), com ws event
- [ ] Refactor endpoints (organizar melhor /admin, /messages)
- [ ] Setting de slowmode - canais
- [ ] Implementar Testes até 80% Coverage
- [ ] Bootstrap do servidor através de arquivo boot.strap
- [ ] Hashed Resync para conexão instável
- [ ] Mais informação no endpoint conexão
- [ ] Reply Notifications Toggle (@ON @OFF)
- [ ] 2P-Auth (Authenticator)
- [ ] SFU com simulcast
- [ ] Bot API (minimal)
- [ ] Mais User Permissions
- [ ] Position em Roles
- [ ] Mention Roles (notification)
- [ ] Mais User Settings
- [ ] Favoritos (GIF, Emoji)
- [ ] Moderação de vídeos
- [ ] Threads
- [ ] Eventos
- [ ] Rich Presence

### E Além...

- [ ] Estudo viabilidade WebTransport 
- [ ] Estudo viabilidade E2EE WebRTC
- [ ] Suporte NoSQL ou particionamento pg

## Arquitetura

Monólito modular. REST e WebSocket compartilham a mesma camada de `services` — os handlers só cuidam de transporte, validação de entrada e resposta.

```
REST ──────────┐
               ▼
          Services
               │
               ▼
          PostgreSQL
               │
               ▼
       WebSocket Hub
               │
               ▼
     Clientes conectados
```

```
backend/
├── cmd/                # entry point
├── internal/
│   ├── handlers/        # HTTP e WebSocket
│   ├── models/           # structs / DTOs
│   ├── services/          # regras de negócio
│   ├── websocket/          # hub, client, eventos
│   ├── storage/             # conexão com o banco
│   ├── middleware/           # auth, rate limit, cors, permissões
│   ├── utils/                 # helpers
│   └── config/                 # variáveis de ambiente
├── attachments/            # arquivos enviados (armazenados por SHA-256)
├── go.mod
└── go.sum
```

## Modelo

- **1 backend = 1 servidor.** Sem multi-tenant, sem federação — cada comunidade roda sua própria instância.
- **Servidor público ou com senha.** Acesso público é só conectar na URL; servidor privado exige senha, validada contra usuário já autenticado (sessão via cookie `HttpOnly` + JWT).
- **Servidor autoritativo.** O cliente nunca é fonte de verdade — permissão, presença, validação de arquivo e estado de canal são sempre decididos e persistidos no backend.
- **Attachments endereçados por conteúdo** (SHA-256), com deduplicação automática.
- **Thumbnails e Embeds** Processamento de thumbnails muito robusto com etiqueta para robots.txt (oEmbed, OpenGraph, Youtube etc.). Previews automáticos de link e embeds personalizados compartilham o mesmo modelo `Embed`.
- **Roles** Sistema de roles simplificado com permissões para acessar canal, moderação e administração.
- **Manutenção Automática** Crons autônomas que visam limpar e corrigir estados inválidos do servidor.
- **Logging** Logs de interações dos usuários que visa cumprir LGPD e GDRP, sem log explicito de IP e com limpeza frequente. 
- **Moderação Automática Robusta** Bloqueio de conteúdo inaquado usando state-of-art reconhecimento de imagens com IA local.
- **Suporte a WebRTC** Áudio, Vídeo e Screenshare, ainda em estado de maturação, mas implementado com boas práticas.

## Pré-requisitos:
* Go 1.21+, Docker (para o Postgres), [Goose](https://github.com/pressly/goose).
* Python 3.10+ (moderação de imagens)
* ~3GB RAM para processamento de thumbnails e links.

Versão leve: 
* 256MB-1GB RAM com processamento de thumbnails e links desativados:
```
.env:
     THUMBNAIL_ENABLED=false
```

## Rodando para desenvolvimento

```bash
# banco
cd infra && docker-compose up -d
```

```bash
# migrations
# necessário configurar .env do goose na pasta infra
goose up
```

```bash
# backend
chmod +x build-and-run.sh
./build-and-run.sh
```

## Deploy em Sistema Linux (BD + Serviço SYSTEMD)
Script que instala o servidor em /opt/papo com todos os pré-requisitos, roda o pg em docker, cria segredos em runtime, precisa rodar com sudo.

```bash
# backend
chmod +x deploy.sh
sudo ./deploy.sh
```

Backend sobe em `http://localhost:8080`, WebSocket em `ws://localhost:8080/ws`.

## Stress Test
Script que testa a performance do servidor gerando muitas mensagens e diversas interações de usuários. Demora alguns minutos pra rodar e deixa ~3GB de dados temporários que podem ser excluídos com um comando.

```bash
# backend
chmod +x stress.sh
./stress.sh
```

O teste executa leituras, escritas, buscas e manutenção de dados de forma concorrente sobre um volume crescente de mensagens.

O objetivo é medir degradação sob carga extrema, não representar tráfego típico de produção.

O servidor permanece operacional durante todo o teste, enquanto a latência de cauda aumenta conforme crescem o volume de dados e a contenção no banco.

<p align="center">
  <img src="./stress-test-performance.svg" alt="Stress test performance" width="900">
</p>

### Variáveis de ambiente

```env
SERVER_PORT=8080

# MUDE O USUARIO E SENHA DO DATABASE EM PRODUÇÃO
DATABASE_URL=postgres://papo:papo123@localhost:5432/papo

# Use segredos aleatórios fortes em produção
# Usado para senhas e auth, OBRIGATÓRIA no mínimo 256bits
JWT_SECRET=troque_por_um_segredo_aleatorio

# Usado para que o endpoint de midia não sirva hash padrão
# USE CHAVES DIFERENTES
HMAC_SECRET=segredo_de_midia_unguessable

# Url usada para erros RFC 7807, pode ser deixada em branco sem problema
BASE_URL=https://papo.com/

# Variáveis de usuário
MAX_USERNAME_LENGTH=16
MAX_PASSWORD_LENGTH=64

# Limites de autenticação
AUTH_RATE_LIMIT=5
AUTH_RATE_BURST=10

# Limite geral
RATE_LIMIT=20
RATE_BURST=40

# Origens permitidas, separadas por vírgula
CORS_ORIGINS=http://localhost:5173,https://localhost:5173

# Cookies gerados aceitam frontend hosteado em endereço diferente do backend com false, nem um pouco recomendado por questões de segurança mas necessário em ambientes caseiros e de testes.
SAME_ORIGIN=true

# Desative para reduzir consumo de RAM, mas processamento de imagens será desativado
THUMBNAIL_ENABLED=true

# Ative para a aplicação reconhecer o routing de IPs e Proxy do CloudFlare, recomendado que o operador use CloudFlare proxy (a nuvem laranja) e ative o CSAM interno do mesmo
CLOUDFLARE_PROXY=false

# Se houver nginx/Caddy/HAProxy, liste somente as redes dos proxies que
# conectam diretamente ao backend. X-Forwarded-For é validado contra essa
# cadeia (com fallback para X-Real-IP). Não use junto com CLOUDFLARE_PROXY=true.
TRUSTED_PROXY_CIDRS=127.0.0.1/32,::1/128

# Moderação assíncrona de imagens. Desativada por padrão;
# requer Python 3.10+ com `pip install -r moderation_worker/requirements.txt`.
# off | flag | blur | block (block exclui a mensagem).
MODERATION_ENABLED=false

MODERATION_NUDITY_MODE=block
MODERATION_GORE_MODE=block
MODERATION_NUDITY_THRESHOLD=0.8
MODERATION_GORE_THRESHOLD=0.8

# se usar python env tem que configurar para o endereço do python do env
#MODERATION_WORKER_COMMAND=moderation_worker/<env>/bin/python3
MODERATION_WORKER_COMMAND=python3

# Voz/câmera (SFU embutido). Sem TURN_URLS a sala usa só STUN (funciona em
# redes sem NAT restritivo); com TURN_URLS o TURN_SECRET (HMAC, ≥ 32 bytes)
# é obrigatório para gerar credenciais efêmeras (RFC 5389).
STUN_URLS=stun:stun.l.google.com:19302
TURN_URLS=
TURN_SECRET=

# Porta UDP para MUX, 0 desliga
VOICE_ICE_UDP_PORT=50000

#FCM Notifications
#USE_FCM_RELAY=true liga o worker de push (papo-push), que entrega a cada app pela credencial do projeto Firebase dele.
USE_FCM_RELAY=false

#Um service account por projeto Firebase, separados por vírgula: o app_id de cada um é o project_id do arquivo,
#e o app informa o mesmo valor ("app_id") em PUT /users/me/push-device. Nenhum nome precisa ser combinado.
#GOOGLE_APPLICATION_CREDENTIALS, se definido, entra na lista.
PUSH_FCM_CREDENTIALS=/etc/papo/papo-mobile.json
#Relay remoto, quando a credencial fica com quem mantém o app: um par "app_id=valor" por app.
#PUSH_FCM_RELAYS=meu-fork-123=https://relay.example.com
#PUSH_FCM_RELAY_TOKENS=meu-fork-123=troque-este-token
#Para dispositivos Android registrados com data_only=true, o relay precisa aceitar POST /v1/push
#com targets, data e android.priority="high" e repassar ao FCM sem acrescentar notification.
#O backend recusa (400 push-app-unsupported) o registro de um app sem credencial.
#PUSH_PROVIDERS, PUSH_PROVIDER_* e FCM_RELAY_URL/FCM_RELAY_TOKEN não são mais usados.
#Endereço público da API, como os clientes o digitam ao adicionar o servidor. Com ele (e PUSH_PREVIEW full ou generic)
#o push leva o endereço, os nomes do servidor, do canal e de quem escreveu e a URL pública da imagem do autor, para o
#app montar a notificação com a conta bloqueada. Vazio: o push sai como antes. Reinicie o papo-server e o papo-push.
#PUBLIC_URL=https://api.papo.com
```

## API

Esquema completo em [`openapi.yml`](./openapi.yml).
Esquema contém também os events de audio e vídeo.

| Recurso | Endpoints principais |
|---|---|
| Auth | `/auth/register`, `/auth/login`, `/auth/login_server`, `/auth/whoami`, `/auth/logout` |
| Users | `/users`, `/users/:id/profile`, `/users/profile_batch`, `/users/:id`, `/users/:id/banner`, `/users/:id/ban`, `/users/settings` |
| Servers | `/server` |
| Channels | `/channels`, `/channels/:id`, `/channels/:id/change_position`, `/channels/:id/permissions` |
| Messages | `/channels/:id/messages`, `/messages`, `/messages/:id` |
| Roles | `/roles` |
| Emojis | `/emojis`, `/emojis/:id` |
| Embeds | `/embeds/{embed_id}`, `/embeds/{embed_id}/video` |
| Attachments | `/attachments/:id` `/attachments/:id/thumbnail` |
| Media | `/media/:sha_hash` |
| Search | `/search` |
| Logs | `/admin/audit-logs` |

Erros seguem RFC 7807 (`application/problem+json`), com header `X-Request-ID` em toda resposta.

## WebSocket

Autenticação via o mesmo cookie `Auth` da API REST, validado no handshake.

| Evento | Direção |
|---|---|
| `message`, `message_edit`, `message_delete`, `message_pin` | outbound |
| `message_embeds_update` | outbound |
| `channel_create`, `channel_update`, `channel_delete` | outbound |
| `typing` | inbound / outbound |
| `presence_sync` | unicast (snapshot no connect) |
| `presence_update` | outbound (delta) |
| `presence_activity` | inbound (atividade real do usuário para auto-away efêmero) |
| `user_join` | outbound |
| `avatar_update` | outbound |
| `role_add`, `role_remove`, `role_update`, `role_delete` | outbound |
| `reaction_update` | outbound |
| `heartbeat` / `heartbeat_ack` | inbound / outbound |
| `error` | outbound |

Presença online/offline e o away automático são efêmeros e mantidos só em memória. Away/busy escolhidos manualmente continuam persistidos no Postgres.

## Segurança

- Validação de arquivo por magic number, nunca por extensão ou `Content-Type` declarado
- Rate limiting por IP e usuário em todos os endpoints
- Permission checks por role em cada endpoint sensível
- Proteção contra SSRF em qualquer request de saída 
- Hook plugável para verificação de CSAM (recomendação padrão: Cloudflare CSAM Scanning Tool)
- Proteção contra sequestro de cookies (Refresh Token)
- Suporte a Cloudflare Proxy

## Testes

```bash
go test ./...
```

## Licença

AGPLv3

## AI Disclaimer

Esse projeto foi desenvolvido com a assistência do Qwen3.8-27B, uma IA Local com um custo total de $0 em tokens, usando ferramentas OpenSource sempre que possível.

Foi usada a técnica human-in-the-loop através de um estrito ROADMAP, AGENTS.md e política de segurança, corrigindo e opinando no trabalho da IA sempre que necessário.

[Qwen Team. *Qwen3.8-27B: A New Bar for Coding and Cowork*. August 2026.](https://qwen.ai/home)
