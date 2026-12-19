package platform

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"erp/internal/db"
	"erp/internal/shared/api"
	"erp/internal/shared/crud"
	mailer "erp/internal/shared/mail"
)

const invitationLife = 7 * 24 * time.Hour

type Invitation struct {
	ID string `json:"id" db:"id"`
	InvitationInput
	InvitedBy string    `json:"invited_by" db:"invited_by"`
	CreatedAt time.Time `json:"created_at" db:"created_at"`
	ExpiresAt time.Time `json:"expires_at" db:"expires_at"`
}

type InvitationInput struct {
	Email     string  `json:"email" db:"email"`
	RoleID    string  `json:"role_id" db:"role_id"`
	CompanyID *string `json:"company_id" db:"company_id"`
}

func (in *InvitationInput) Validate() error {
	in.Email = normalizeEmail(in.Email)
	f := api.Fields{}
	checkEmail(f, in.Email)
	return f.Err()
}

var invitations = &crud.Store[Invitation, InvitationInput, *InvitationInput]{
	Entity: "invitation", Table: "invitations", Order: "email", Search: []string{"email"},
}

// invite replaces an earlier invitation for the same email, so it also serves as "send again".
// The answer never says whether the email already has an account.
func (m *module) invite(c *api.Ctx) (any, error) {
	var in InvitationInput
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	if err := in.Validate(); err != nil {
		return nil, err
	}
	if err := (Assignment{in.RoleID, in.CompanyID}).check(c); err != nil {
		return nil, err
	}
	var isMember bool
	var tenantName string
	err := c.Tx.QueryRow(c, `SELECT EXISTS (SELECT 1 FROM member_list WHERE email = $1), (SELECT name FROM tenants)`, in.Email).
		Scan(&isMember, &tenantName)
	if err != nil {
		return nil, err
	}
	if isMember {
		return nil, api.Conflict("already_member", "this person is already a member; reactivate them or change their roles instead")
	}
	if _, err := c.Tx.Exec(c, `DELETE FROM invitations WHERE email = $1`, in.Email); err != nil {
		return nil, err
	}
	token, hash, err := newToken(c.User.TenantID)
	if err != nil {
		return nil, err
	}
	inv, err := invitations.Create(c, in, map[string]any{
		"token_hash": hash, "invited_by": c.User.MemberID, "expires_at": time.Now().Add(invitationLife)})
	if err != nil {
		return nil, err
	}
	c.AfterCommit(m.send(mailer.Message{To: in.Email, Subject: "Invitation to " + tenantName,
		Body: "You are invited to join " + tenantName + ". Open this link within seven days to accept:\n\n" +
			m.AppURL + "/accept-invitation?token=" + token}))
	return inv, nil
}

// acceptInvitation needs no login: the token proves control of the invited email address.
// It never changes an existing account, and it does not log anyone in.
func (m *module) acceptInvitation(r *http.Request) (any, error) {
	var in struct {
		Token    string `json:"token"`
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if err := api.Decode(r, &in); err != nil {
		return nil, err
	}
	tenantID, secret, ok := api.SplitToken(in.Token)
	if !ok {
		return nil, errBadToken
	}
	ctx := r.Context()
	release, err := acquireHashing(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	err = db.With(ctx, m.Pool, db.Tenant, tenantID, func(tx pgx.Tx) error {
		var email string
		var a Assignment
		err := tx.QueryRow(ctx, `
			DELETE FROM invitations WHERE token_hash = $1 AND expires_at > now()
			RETURNING email, role_id::text, company_id::text`, hashSecret(secret)).Scan(&email, &a.RoleID, &a.CompanyID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errBadToken
		}
		if err != nil {
			return err
		}

		if err := db.Enter(ctx, tx, db.Email, email); err != nil {
			return err
		}
		var accountID string
		err = tx.QueryRow(ctx, `SELECT id::text FROM accounts WHERE email = $1`, email).Scan(&accountID)
		if errors.Is(err, pgx.ErrNoRows) {
			name := strings.TrimSpace(in.Name)
			f := api.Fields{}
			checkName(f, name)
			checkPassword(f, "password", in.Password)
			if err := f.Err(); err != nil {
				return err
			}
			passwordHash, hashErr := hashPassword(in.Password)
			if hashErr != nil {
				return hashErr
			}
			err = tx.QueryRow(ctx, `INSERT INTO accounts (email, name, password_hash) VALUES ($1, $2, $3) RETURNING id::text`,
				email, name, passwordHash).Scan(&accountID)
		}
		if err != nil {
			return err
		}

		if err := db.Enter(ctx, tx, db.Tenant, tenantID); err != nil {
			return err
		}
		var memberID string
		err = tx.QueryRow(ctx, `INSERT INTO members (tenant_id, account_id) VALUES ($1, $2) RETURNING id::text`,
			tenantID, accountID).Scan(&memberID)
		if err != nil {
			return err
		}
		if err := addRole(ctx, tx, tenantID, memberID, a); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO audit_log (tenant_id, member_id, action, entity, entity_id) VALUES ($1, $2::uuid, 'join', 'member', $2::uuid::text)`,
			tenantID, memberID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]string{"tenant_id": tenantID}, nil
}

func (m *module) registerInvitations(r *api.Router) {
	const path, item = "/v1/invitations", "/v1/invitations/{id}"
	r.Handle(api.Route{Method: "GET", Path: path, Permission: "invitation.read",
		Do: func(c *api.Ctx) (any, error) { return invitations.List(c) }})
	r.Handle(api.Route{Method: "POST", Path: path, Permission: "invitation.create", Status: http.StatusCreated, Do: m.invite})
	r.Handle(api.Route{Method: "DELETE", Path: item, Permission: "invitation.delete",
		Do: func(c *api.Ctx) (any, error) {
			id, err := c.ID()
			if err != nil {
				return nil, err
			}
			return nil, invitations.Delete(c, id)
		}})
}
