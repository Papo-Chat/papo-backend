package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"papo/internal/models"
)

// userColumns inclui password_hash e é usado somente por GetUserByUsername,
// que é a única função autorizada a retornar o hash do banco.
const userColumns = "id, username, nickname, password_hash, avatar_media, banner_media, description, banned, reset_password, connection_violation, last_ip, status, status_message, typing, status_updated_at, created_at"

// userPublicColumns é a visão de usuário sem password_hash, usada por todas
// as demais funções.
const userPublicColumns = "id, username, nickname, avatar_media, banner_media, description, banned, reset_password, connection_violation, last_ip, status, status_message, typing, status_updated_at, created_at"

// userSummaryColumns é a visão reduzida para listagens (GET /users).
const userSummaryColumns = "id, username, nickname, banned, status, status_message, typing, status_updated_at, created_at"

func scanUser(row rowScanner) (models.User, error) {
	var user models.User
	err := row.Scan(
		&user.ID,
		&user.Username,
		&user.Nickname,
		&user.PasswordHash,
		&user.AvatarMedia,
		&user.BannerMedia,
		&user.Description,
		&user.Banned,
		&user.ResetPassword,
		&user.ConnectionViolation,
		&user.LastIP,
		&user.Status,
		&user.StatusMessage,
		&user.Typing,
		&user.StatusUpdatedAt,
		&user.CreatedAt,
	)
	if err != nil {
		return models.User{}, err
	}

	return user, nil
}

func scanUserPublic(row rowScanner) (models.User, error) {
	var user models.User
	err := row.Scan(
		&user.ID,
		&user.Username,
		&user.Nickname,
		&user.AvatarMedia,
		&user.BannerMedia,
		&user.Description,
		&user.Banned,
		&user.ResetPassword,
		&user.ConnectionViolation,
		&user.LastIP,
		&user.Status,
		&user.StatusMessage,
		&user.Typing,
		&user.StatusUpdatedAt,
		&user.CreatedAt,
	)
	if err != nil {
		return models.User{}, err
	}

	return user, nil
}

func scanUserSummary(row rowScanner) (models.UserSummary, error) {
	var user models.UserSummary
	err := row.Scan(
		&user.ID,
		&user.Username,
		&user.Nickname,
		&user.Banned,
		&user.Status,
		&user.StatusMessage,
		&user.Typing,
		&user.StatusUpdatedAt,
		&user.CreatedAt,
	)
	if err != nil {
		return models.UserSummary{}, err
	}

	return user, nil
}

// CreateUser cria um novo usuário com settings padrão e retorna o registro criado.
func CreateUser(ctx context.Context, username, passwordHash, ip string) (models.User, models.UserSettings, error) {
	tx, err := GetDB().BeginTx(ctx, nil)
	if err != nil {
		return models.User{}, models.UserSettings{}, fmt.Errorf("falha ao criar usuário: %w", err)
	}
	defer tx.Rollback()

	user, err := scanUserPublic(tx.QueryRowContext(ctx, "INSERT INTO users (username, password_hash, last_ip) VALUES ($1, $2, $3) RETURNING "+userPublicColumns,
		username, passwordHash, ip))
	if err != nil {
		return models.User{}, models.UserSettings{}, mapStorageError(err)
	}

	defaultConfigJSON, err := json.Marshal(models.DefaultUserConfig())
	if err != nil {
		return models.User{}, models.UserSettings{}, fmt.Errorf("falha ao codificar configurações padrão do usuário: %w", err)
	}

	userSettings, err := scanUserSettings(tx.QueryRowContext(ctx,
		`INSERT INTO user_settings (user_id, config, version) VALUES ($1, $2, $3) RETURNING `+userSettingsColumns,
		user.ID, string(defaultConfigJSON), models.CurrentVersion,
	))
	if err != nil {
		return models.User{}, models.UserSettings{}, mapStorageError(err)
	}

	if err := tx.Commit(); err != nil {
		return models.User{}, models.UserSettings{}, fmt.Errorf("falha ao criar usuário: %w", err)
	}

	return user, userSettings, nil
}

// GetUserByID busca um usuário pelo id, sem o password_hash.
func GetUserByID(ctx context.Context, id string) (models.User, error) {
	row := GetDB().QueryRowContext(ctx,
		"SELECT "+userPublicColumns+" FROM users WHERE id = $1",
		id,
	)

	user, err := scanUserPublic(row)
	if err != nil {
		return models.User{}, mapStorageError(err)
	}

	return user, nil
}

// GetUsersByIDs busca os usuários pelos ids informados, sem o password_hash.
// Retorna apenas os usuários encontrados.
func GetUsersByIDs(ctx context.Context, ids []string) ([]models.User, error) {
	if len(ids) == 0 {
		return []models.User{}, nil
	}

	rows, err := GetDB().QueryContext(ctx,
		"SELECT "+userPublicColumns+" FROM users WHERE id = ANY($1)",
		ids,
	)
	if err != nil {
		return nil, fmt.Errorf("falha ao buscar usuários por ids: %w", err)
	}
	defer rows.Close()

	users := make([]models.User, 0, len(ids))
	for rows.Next() {
		user, err := scanUserPublic(rows)
		if err != nil {
			return nil, fmt.Errorf("falha ao ler usuário: %w", err)
		}
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("falha ao buscar usuários por ids: %w", err)
	}

	return users, nil
}

// GetUserSummariesByIDs busca UserSummary pelos ids informados.
func GetUserSummariesByIDs(ctx context.Context, ids []string) ([]models.UserSummary, error) {
	if len(ids) == 0 { return []models.UserSummary{}, nil }
	rows, err := GetDB().QueryContext(ctx, "SELECT "+userSummaryColumns+" FROM users WHERE id = ANY($1)", ids)
	if err != nil { return nil, fmt.Errorf("falha ao buscar resumos de usuários por ids: %w", err) }
	defer rows.Close()
	users := make([]models.UserSummary, 0, len(ids))
	for rows.Next() {
		user, err := scanUserSummary(rows)
		if err != nil { return nil, fmt.Errorf("falha ao ler resumo de usuário: %w", err) }
		users = append(users, user)
	}
	if err := rows.Err(); err != nil { return nil, fmt.Errorf("falha ao buscar resumos de usuários por ids: %w", err) }
	return users, nil
}

// GetUserByUsername busca um usuário pelo username, incluindo o password_hash.
// É a única função que retorna o hash do banco e deve ser usada somente
// internamente para validação de senha.
func GetUserByUsername(ctx context.Context, username string) (models.User, error) {
	row := GetDB().QueryRowContext(ctx,
		"SELECT "+userColumns+" FROM users WHERE username = $1",
		username,
	)

	user, err := scanUser(row)
	if err != nil {
		return models.User{}, mapStorageError(err)
	}

	return user, nil
}

// ListUsers lista os usuários ordenados por data de criação, sem campos
// sensíveis ou densos.
// Se since for fornecido, retorna apenas usuários criados após esse
// timestamp; se lastID for fornecido junto, o cursor é o par (created_at, id)
// e o filtro inclui usuários criados no mesmo timestamp com id maior que
// lastID (evita pular usuários com timestamp igual).
// Se limit for > 0, retorna no máximo limit usuários.
func ListUsers(ctx context.Context, since *time.Time, lastID string, limit int) ([]models.UserSummary, error) {
	return ListUsersOrdered(ctx, since, lastID, true, limit)
}

func ListUsersOrdered(ctx context.Context, since *time.Time, lastID string, orderAsc bool, limit int) ([]models.UserSummary, error) {
	query := "SELECT " + userSummaryColumns + " FROM users"
	args := []any{}
	op, order := "<", "DESC"
	if orderAsc { op, order = ">", "ASC" }
	if since != nil {
		if lastID != "" {
			query += " WHERE (created_at " + op + " $" + strconv.Itoa(len(args)+1) +
				" OR (created_at = $" + strconv.Itoa(len(args)+1) +
				" AND id " + op + " $" + strconv.Itoa(len(args)+2) + "))"
			args = append(args, *since, lastID)
		} else {
			query += " WHERE created_at " + op + " $" + strconv.Itoa(len(args)+1)
			args = append(args, *since)
		}
	}
	query += " ORDER BY created_at " + order + ", id " + order
	if limit > 0 {
		query += " LIMIT $" + strconv.Itoa(len(args)+1)
		args = append(args, limit)
	}

	rows, err := GetDB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("falha ao listar usuários: %w", err)
	}
	defer rows.Close()

	users := make([]models.UserSummary, 0)
	for rows.Next() {
		user, err := scanUserSummary(rows)
		if err != nil {
			return nil, fmt.Errorf("falha ao ler usuário: %w", err)
		}
		users = append(users, user)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("falha ao listar usuários: %w", err)
	}

	return users, nil
}

// UpdateUser atualiza os campos de perfil do usuário (nickname, status,
// description e typing) e retorna o registro atualizado, sem o password_hash.
// Typing nil não altera a coluna (campo opcional da API).
func UpdateUser(ctx context.Context, id string, user models.User) (models.User, error) {
	row := GetDB().QueryRowContext(ctx,
		`UPDATE users
		 SET nickname = $2, status_message = $3, status_updated_at = $4, description = $5,
		     typing = COALESCE($6, typing)
		 WHERE id = $1
		 RETURNING `+userPublicColumns,
		id, user.Nickname, user.StatusMessage, user.StatusUpdatedAt, user.Description, user.Typing,
	)

	updated, err := scanUserPublic(row)
	if err != nil {
		return models.User{}, mapStorageError(err)
	}

	return updated, nil
}

// UpdateUserAvatar atualiza SOMENTE a referência do avatar do usuário
// (media_sha_hash do blob; nil remove o avatar).
func UpdateUserAvatar(ctx context.Context, avatarMedia *string, id string) error {
	result, err := GetDB().ExecContext(ctx,
		"UPDATE users SET avatar_media = $2 WHERE id = $1",
		id, avatarMedia,
	)
	if err != nil {
		return fmt.Errorf("falha ao atualizar avatar do usuário: %w", err)
	}

	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}

	return nil
}

// GetUserAvatarMedia retorna SOMENTE a referência do avatar do usuário
// (media_sha_hash; nil quando o usuário não tem avatar). Retorna ErrNotFound
// quando o usuário não existe.
func GetUserAvatarMedia(ctx context.Context, id string) (*string, error) {
	var avatarMedia sql.NullString
	err := GetDB().QueryRowContext(ctx,
		"SELECT avatar_media FROM users WHERE id = $1", id,
	).Scan(&avatarMedia)
	if err != nil {
		return nil, mapStorageError(err)
	}

	if !avatarMedia.Valid {
		return nil, nil
	}

	return &avatarMedia.String, nil
}

// UpdateUserBanner atualiza SOMENTE a referência do banner do usuário
// (media_sha_hash do blob; nil remove o banner).
func UpdateUserBanner(ctx context.Context, bannerMedia *string, id string) error {
	result, err := GetDB().ExecContext(ctx,
		"UPDATE users SET banner_media = $2 WHERE id = $1",
		id, bannerMedia,
	)
	if err != nil {
		return fmt.Errorf("falha ao atualizar banner do usuário: %w", err)
	}

	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}

	return nil
}

// UpdateUserStatus atualiza SOMENTE o status persistido do usuário
// (away/busy; nil remove o status).
func UpdateUserStatus(ctx context.Context, id string, status *string) error {
	result, err := GetDB().ExecContext(ctx,
		"UPDATE users SET status = $2 WHERE id = $1",
		id, status,
	)
	if err != nil {
		return fmt.Errorf("falha ao atualizar status do usuário: %w", err)
	}

	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}

	return nil
}

// UpdateUserLastIP atualiza o último IP de conexão do usuário.
func UpdateUserLastIP(ctx context.Context, id, ip string) error {
	result, err := GetDB().ExecContext(ctx,
		"UPDATE users SET last_ip = $2 WHERE id = $1",
		id, ip,
	)
	if err != nil {
		return fmt.Errorf("falha ao atualizar last_ip do usuário: %w", err)
	}

	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}

	return nil
}

// A mesma regra vale para a permissão de administrar o servidor e para
// a isenção do bloqueio por IP. u é a conta que está sendo avaliada.
const canManageServerSQL = `(
	EXISTS (SELECT 1 FROM servers WHERE owner_id = u.id)
	OR EXISTS (
		SELECT 1 FROM user_roles ur JOIN roles r ON r.id = ur.role_id
		WHERE ur.user_id = u.id AND r.permissions @> '{"manage_server": true}'
	)
)`

// CanManageServer indica se o usuário é dono ou tem uma role com manage_server.
func CanManageServer(ctx context.Context, userID string) (bool, error) {
	var allowed bool
	err := GetDB().QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM users u WHERE u.id = $1 AND `+canManageServerSQL+`)`,
		userID,
	).Scan(&allowed)
	return allowed, err
}

// A prévia e o banimento consultam as mesmas contas. A transação refaz
// a consulta porque o IP ou as permissões podem mudar até a confirmação.
const ipBanAccountsSQL = `SELECT u.id, u.username, ` + canManageServerSQL + ` AS exempt
	FROM users u WHERE u.last_ip = $1 AND u.id <> $2`

// PreviewBan lista as outras contas afetadas e as isentas do bloqueio por IP.
func PreviewBan(ctx context.Context, targetID string) (models.BanPreview, error) {
	preview := models.BanPreview{Affected: []models.BanAccount{}, Exempt: []models.BanAccount{}}
	var ip sql.NullString
	var owner bool
	err := GetDB().QueryRowContext(ctx,
		`SELECT last_ip, EXISTS (SELECT 1 FROM servers WHERE owner_id = u.id)
		 FROM users u WHERE u.id = $1`, targetID,
	).Scan(&ip, &owner)
	if err != nil {
		return preview, mapStorageError(err)
	}
	if owner {
		return preview, ErrServerOwner
	}
	if ip.String == "" {
		return preview, nil
	}

	rows, err := GetDB().QueryContext(ctx, ipBanAccountsSQL+" ORDER BY u.username", ip.String, targetID)
	if err != nil {
		return preview, err
	}
	defer rows.Close()
	for rows.Next() {
		var account models.BanAccount
		var exempt bool
		if err := rows.Scan(&account.ID, &account.Username, &exempt); err != nil {
			return preview, err
		}
		if exempt {
			preview.Exempt = append(preview.Exempt, account)
		} else {
			preview.Affected = append(preview.Affected, account)
		}
	}
	return preview, rows.Err()
}

func usersBlockedByIP(ctx context.Context, tx *sql.Tx, targetID, ip string) ([]string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT id FROM (`+ipBanAccountsSQL+`) AS accounts WHERE NOT exempt`,
		ip, targetID,
	)
	if err != nil {
		return nil, fmt.Errorf("falha ao buscar usuários pelo IP: %w", err)
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// HasBannedUserByIP indica se algum banimento inclui o IP informado.
func HasBannedUserByIP(ctx context.Context, ip string) (bool, error) {
	if ip == "" {
		return false, nil
	}
	var exists bool
	err := GetDB().QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM users WHERE banned AND ban_ip AND last_ip = $1)",
		ip,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("falha ao verificar usuários banidos por IP: %w", err)
	}

	return exists, nil
}

// ErrServerOwner indica uma tentativa de banir o dono do servidor.
var ErrServerOwner = errors.New("usuário é dono do servidor")

// SetUserBanned devolve as contas cujas conexões WebSocket devem ser
// encerradas depois do commit. Desbanir não reativa sessões antigas.
func SetUserBanned(ctx context.Context, id string, banned, banIP bool) ([]string, error) {
	owner, err := UserOwnsAnyServer(ctx, id)
	if err != nil {
		return nil, err
	}
	if owner {
		return nil, ErrServerOwner
	}

	tx, err := GetDB().BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("falha ao iniciar atualização de banimento: %w", err)
	}
	defer tx.Rollback()

	var ip sql.NullString
	err = tx.QueryRowContext(ctx,
		"UPDATE users SET banned = $2, ban_ip = $3 WHERE id = $1 RETURNING id, last_ip",
		id, banned, banned && banIP,
	).Scan(&id, &ip)
	if err != nil {
		return nil, mapStorageError(err)
	}

	var ids []string
	if banned {
		ids = []string{id}
		if banIP && ip.String != "" {
			others, err := usersBlockedByIP(ctx, tx, id, ip.String)
			if err != nil {
				return nil, err
			}
			ids = append(ids, others...)
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE user_connections SET replaced_at = now() WHERE user_id = ANY($1) AND replaced_at IS NULL",
			ids,
		); err != nil {
			return nil, fmt.Errorf("falha ao revogar sessões no banimento: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("falha ao confirmar atualização de banimento: %w", err)
	}
	return ids, nil
}

// IsUserBanned retorna o estado de banimento atual do usuário.
// Retorna ErrNotFound quando o usuário não existe.
func IsUserBanned(ctx context.Context, id string) (bool, error) {
	var banned bool
	if err := GetDB().QueryRowContext(ctx,
		"SELECT banned FROM users WHERE id = $1",
		id,
	).Scan(&banned); err != nil {
		return false, mapStorageError(err)
	}
	return banned, nil
}

// UpdateUserPassword substitui o hash de senha do usuário, reinicia a flag de
// reset de senha (users.reset_password = FALSE), limpa a flag de violação de
// conexão (users.connection_violation = FALSE) e revoga todas as conexões de
// autenticação ativas do usuário — tudo em uma única transação: a troca de
// senha derruba as sessões existentes (proteção contra sequestro de cookie).
// Retorna ErrNotFound quando o usuário não existe.
func UpdateUserPassword(ctx context.Context, id, passwordHash string) error {
	tx, err := GetDB().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("falha ao atualizar a senha do usuário: %w", err)
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx,
		"UPDATE users SET password_hash = $2, reset_password = FALSE, connection_violation = FALSE WHERE id = $1",
		id, passwordHash,
	)
	if err != nil {
		return fmt.Errorf("falha ao atualizar a senha do usuário: %w", err)
	}

	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}

	if _, err := tx.ExecContext(ctx,
		"UPDATE user_connections SET replaced_at = now() WHERE user_id = $1 AND replaced_at IS NULL",
		id,
	); err != nil {
		return fmt.Errorf("falha ao revogar as conexões do usuário: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("falha ao atualizar a senha do usuário: %w", err)
	}

	return nil
}

// SetUserResetPassword marca o usuário para redefinir a senha
// (users.reset_password = TRUE). Retorna ErrNotFound quando o usuário não existe.
func SetUserResetPassword(ctx context.Context, id string) error {
	result, err := GetDB().ExecContext(ctx,
		"UPDATE users SET reset_password = TRUE WHERE id = $1",
		id,
	)
	if err != nil {
		return fmt.Errorf("falha ao marcar o usuário para reset de senha: %w", err)
	}

	if n, _ := result.RowsAffected(); n == 0 {
		return ErrNotFound
	}

	return nil
}
