package service

import (
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const GrafanaCookieName = "new_api_grafana"
const grafanaTokenUse = "grafana"

// Grafana borrows a live browser session, never an independent login. Its
// purpose-specific signing key prevents the cookie being used as an API JWT.
func IssueGrafanaSession(identity AuthIdentity) (string, int64, error) {
	_, user, err := ValidateLoginSession(identity)
	if err != nil {
		return "", 0, err
	}
	if user.Role < common.RoleAdminUser {
		return "", 0, ErrAuthTokenInvalid
	}
	now := time.Now()
	expires := now.Add(AccessTokenTTL)
	claims := authClaims{
		TokenUse: grafanaTokenUse, SessionID: identity.SessionID,
		UserAuthVersion: identity.UserAuthVersion, SessionVersion: identity.SessionVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: authTokenIssuer, Subject: strconv.Itoa(identity.UserID), Audience: jwt.ClaimStrings{authTokenAudience},
			ExpiresAt: jwt.NewNumericDate(expires), NotBefore: jwt.NewNumericDate(now), IssuedAt: jwt.NewNumericDate(now), ID: uuid.NewString(),
		},
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(authSigningKey(grafanaTokenUse))
	return signed, expires.Unix(), err
}

func ValidateGrafanaSession(raw string) (*model.UserBase, AuthIdentity, error) {
	claims, err := parseAuthClaims(raw, grafanaTokenUse, authSigningKey(grafanaTokenUse))
	if err != nil {
		return nil, AuthIdentity{}, err
	}
	id, err := strconv.Atoi(claims.Subject)
	if err != nil || id <= 0 {
		return nil, AuthIdentity{}, ErrAuthTokenInvalid
	}
	identity := AuthIdentity{UserID: id, SessionID: claims.SessionID, UserAuthVersion: claims.UserAuthVersion, SessionVersion: claims.SessionVersion}
	_, user, err := ValidateLoginSession(identity)
	if err != nil {
		return nil, AuthIdentity{}, err
	}
	if user.Role < common.RoleAdminUser {
		return nil, AuthIdentity{}, ErrAuthTokenInvalid
	}
	return user, identity, nil
}
