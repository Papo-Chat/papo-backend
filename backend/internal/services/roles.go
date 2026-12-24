package services

import (
	"context"
	"errors"
	"regexp"
	"unicode/utf8"

	"papo/internal/models"
	"papo/internal/storage"
)

// ErrRoleNameTaken indica que o nome da role já existe.
var ErrRoleNameTaken = errors.New("nome da role já existe")

// ErrUserRoleNotFound indica que o usuário não possui a role atribuída.
var ErrUserRoleNotFound = errors.New("role não atribuída ao usuário")

// maxRoleNameLength é o tamanho máximo do nome de uma role (32 caracteres, README).
const maxRoleNameLength = 32

// hexColorPattern valida cores no formato hexadecimal #RRGGBB (ex.: #FF0000).
var hexColorPattern = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

// ListRoles lista as roles (README: GET /roles).
func ListRoles(ctx context.Context) ([]models.Role, error) {
	return storage.ListRoles(ctx)
}

// CreateRole cria uma role (README: POST /roles).
// Retorna ErrInvalidInput quando o nome está vazio ou acima de 32 caracteres ou
// quando a cor não é um hexadecimal #RRGGBB e ErrRoleNameTaken quando o nome
// já está em uso.
func CreateRole(ctx context.Context, actorID, name string, color *string, permissions models.RolePermissions) (models.Role, error) {
	role, _, err := CreateRoleWithMembers(ctx, actorID, name, color, permissions, nil)
	return role, err
}

// CreateRoleWithMembers cria a role como CreateRole e, na mesma transação, a
// atribui às pessoas de  (README: campo opcional  de
// POST /roles). Retorna a role e os ids de quem a recebeu, para o handler
// distribuir role_add a cada um. Sem  o comportamento é o de sempre.
// Além dos erros de CreateRole, retorna ErrUserNotFound quando alguma pessoa
// não existe; nesse caso a role não é criada.
func CreateRoleWithMembers(ctx context.Context, actorID, name string, color *string, permissions models.RolePermissions,users []string) (models.Role, []string, error) {
	if name == "" || utf8.RuneCountInString(name) > maxRoleNameLength {
		return models.Role{}, nil, ErrInvalidInput
	}

	if color != nil && !hexColorPattern.MatchString(*color) {
		return models.Role{}, nil, ErrInvalidInput
	}

	role, members, err := storage.CreateRoleWithMembers(ctx, name, color, permissions, users)
	switch {
	case errors.Is(err, storage.ErrUniqueViolation):
		return models.Role{}, nil, ErrRoleNameTaken
	case errors.Is(err, storage.ErrInitialRoleMemberNotFound):
		return models.Role{}, nil, ErrUserNotFound
	case err != nil:
		return models.Role{}, nil, err
	}

	RecordAudit(ctx, AuditEntry{
		ActorID:    actorID,
		Action:     ActionRoleCreate,
		EntityType: EntityRole,
		EntityID:   &role.ID,
		Metadata:   map[string]any{"name": name},
	})
	// Cada pessoa que nasce com a role fica no audit como uma atribuição,
	// igual a POST /users/:user_id/roles, para o histórico não depender de
	// como a role foi atribuída.
	for _, memberID := range members {
		RecordAudit(ctx, AuditEntry{
			ActorID:      actorID,
			Action:       ActionUserRoleAssign,
			EntityType:   EntityUserRole,
			TargetUserID: &memberID,
			Metadata:     map[string]any{"role_id": role.ID},
		})
	}

	return role, members, nil
}

// UpdateRole atualiza o nome, a cor e as permissões de uma role
// (README: PUT /roles/:role_id).
// Retorna ErrRoleNotFound quando a role não existe, ErrInvalidInput quando o
// nome está vazio ou acima de 32 caracteres ou quando a cor não é um
// hexadecimal #RRGGBB e ErrRoleNameTaken quando o nome já está em uso.
func UpdateRole(ctx context.Context, actorID, roleID, name string, color *string, permissions models.RolePermissions) (models.Role, error) {
	if roleID == "" {
		return models.Role{}, ErrRoleNotFound
	}

	if name == "" || utf8.RuneCountInString(name) > maxRoleNameLength {
		return models.Role{}, ErrInvalidInput
	}

	if color != nil && !hexColorPattern.MatchString(*color) {
		return models.Role{}, ErrInvalidInput
	}

	updated, err := storage.UpdateRole(ctx, roleID, models.Role{
		Name:        name,
		Color:       color,
		Permissions: permissions,
	})
	if errors.Is(err, storage.ErrUniqueViolation) {
		return models.Role{}, ErrRoleNameTaken
	}
	if errors.Is(err, storage.ErrNotFound) {
		return models.Role{}, ErrRoleNotFound
	}
	if err != nil {
		return models.Role{}, err
	}

	RecordAudit(ctx, AuditEntry{
		ActorID:    actorID,
		Action:     ActionRoleUpdate,
		EntityType: EntityRole,
		EntityID:   &roleID,
		Metadata:   map[string]any{"name": name},
	})

	return updated, nil
}

// DeleteRole exclui uma role (README: DELETE /roles/:role_id). O storage remove
// a role, as atribuições dos usuários (ON DELETE CASCADE) e as entradas das
// permissões dos canais, de forma atômica.
// Retorna ErrRoleNotFound quando a role não existe.
func DeleteRole(ctx context.Context, actorID, roleID string) error {
	if roleID == "" {
		return ErrRoleNotFound
	}

	if err := storage.DeleteRole(ctx, roleID); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return ErrRoleNotFound
		}
		return err
	}

	recheckVoiceAccess("")

	RecordAudit(ctx, AuditEntry{
		ActorID:    actorID,
		Action:     ActionRoleDelete,
		EntityType: EntityRole,
		EntityID:   &roleID,
	})

	return nil
}

// AssignUserRole atribui uma role a um usuário (README: POST //:user_id/roles).
// Atribuir uma role já atribuída é idempotente: retorna a atribuição existente.
// Retorna ErrUserNotFound quando o usuário não existe e ErrRoleNotFound quando
// a role não existe.
func AssignUserRole(ctx context.Context, actorID, userID, roleID string) (models.UserRole, error) {
	if userID == "" {
		return models.UserRole{}, ErrUserNotFound
	}
	if roleID == "" {
		return models.UserRole{}, ErrRoleNotFound
	}

	if _, err := storage.GetUserByID(ctx, userID); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return models.UserRole{}, ErrUserNotFound
		}
		return models.UserRole{}, err
	}

	if _, err := storage.GetRoleByID(ctx, roleID); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return models.UserRole{}, ErrRoleNotFound
		}
		return models.UserRole{}, err
	}

	userRole, err := storage.AssignUserRole(ctx, userID, roleID)
	if errors.Is(err, storage.ErrUniqueViolation) {
		// Atribuição já existente (idempotente): retorna a atribuição atual.
		userRole, err = storage.GetUserRole(ctx, userID, roleID)
		if err != nil {
			return models.UserRole{}, err
		}
	}
	if err != nil {
		return models.UserRole{}, err
	}

	RecordAudit(ctx, AuditEntry{
		ActorID:      actorID,
		Action:       ActionUserRoleAssign,
		EntityType:   EntityUserRole,
		TargetUserID: &userID,
		Metadata:     map[string]any{"role_id": roleID},
	})

	return userRole, nil
}

// RemoveUserRole remove a atribuição de uma role de um usuário
// (README: DELETE //:user_id/roles/:role_id).
// Retorna ErrUserNotFound quando o usuário não existe, ErrRoleNotFound quando a
// role não existe e ErrUserRoleNotFound quando o usuário não possui a role.
func RemoveUserRole(ctx context.Context, actorID, userID, roleID string) error {
	if userID == "" {
		return ErrUserNotFound
	}
	if roleID == "" {
		return ErrRoleNotFound
	}

	if _, err := storage.GetUserByID(ctx, userID); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return ErrUserNotFound
		}
		return err
	}

	if _, err := storage.GetRoleByID(ctx, roleID); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return ErrRoleNotFound
		}
		return err
	}

	if err := storage.RemoveUserRole(ctx, userID, roleID); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return ErrUserRoleNotFound
		}
		return err
	}

	recheckVoiceAccess("")

	RecordAudit(ctx, AuditEntry{
		ActorID:      actorID,
		Action:       ActionUserRoleRemove,
		EntityType:   EntityUserRole,
		TargetUserID: &userID,
		Metadata:     map[string]any{"role_id": roleID},
	})

	return nil
}
