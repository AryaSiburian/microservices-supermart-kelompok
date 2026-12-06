package middleware

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/nusantara-supermart/backend/pkg/config"
)

func loadSymmetricJWKSecret(t *testing.T) []byte {
	t.Helper()
	jwkPath := filepath.Join("..", "..", "..", "gateway", "symmetric-key.json")
	raw, err := os.ReadFile(jwkPath)
	if err != nil {
		t.Fatalf("failed reading symmetric-key.json: %v", err)
	}
	var jwks struct {
		Keys []struct {
			Kty string `json:"kty"`
			Alg string `json:"alg"`
			K   string `json:"k"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(raw, &jwks); err != nil || len(jwks.Keys) == 0 {
		t.Fatalf("invalid symmetric-key.json: %v", err)
	}
	secretBytes, err := base64.RawURLEncoding.DecodeString(jwks.Keys[0].K)
	if err != nil {
		t.Fatalf("failed base64url decoding JWK k: %v", err)
	}
	return secretBytes
}

func testConfig(t *testing.T) *config.Config {
	t.Helper()
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		secret = string(loadSymmetricJWKSecret(t))
	}
	return &config.Config{
		JWTSecret: secret,
		JWTExpiry: "1h",
	}
}

func TestGenerateTokenIncludesSubRolesAndMatchesSymmetricJWK(t *testing.T) {
	cfg := testConfig(t)
	secretBytes := loadSymmetricJWKSecret(t)

	tokenStr, err := GenerateToken("u0000001-0000-0000-0000-000000000001", "admin@nusantara.co.id", "SUPER_ADMIN", cfg)
	if err != nil {
		t.Fatalf("GenerateToken failed: %v", err)
	}

	claims := &JWTClaims{}
	parsed, err := jwt.ParseWithClaims(tokenStr, claims, func(tok *jwt.Token) (interface{}, error) {
		return secretBytes, nil
	})
	if err != nil || !parsed.Valid {
		t.Fatalf("token failed verification with JWK key: %v", err)
	}
	if parsed.Header["kid"] != "supermart-hs256" {
		t.Errorf("expected kid=supermart-hs256, got %v", parsed.Header["kid"])
	}
	if claims.Subject != "u0000001-0000-0000-0000-000000000001" {
		t.Errorf("expected sub=u0000001-0000-0000-0000-000000000001, got %q", claims.Subject)
	}
	if claims.UserID != "u0000001-0000-0000-0000-000000000001" {
		t.Errorf("expected user_id=u0000001-0000-0000-0000-000000000001, got %q", claims.UserID)
	}
	if claims.Role != "SUPER_ADMIN" {
		t.Errorf("expected role=SUPER_ADMIN, got %q", claims.Role)
	}
	if len(claims.Roles) != 1 || claims.Roles[0] != "SUPER_ADMIN" {
		t.Errorf("expected roles=[SUPER_ADMIN] for KrakenD roles_key validation, got %v", claims.Roles)
	}
	if claims.IssuedAt == nil || claims.ExpiresAt == nil {
		t.Errorf("expected iat and exp claims to be populated")
	}
}

func TestAuthRequiredGatewayHeadersAndRBAC(t *testing.T) {
	cfg := testConfig(t)
	app := fiber.New()

	app.Post("/admin/products", AuthRequired(cfg), RolesRequired("SUPER_ADMIN"), func(c fiber.Ctx) error {
		userID, userRole := GetVerifiedIdentity(c)
		return c.JSON(fiber.Map{
			"user_id": userID,
			"role":    userRole,
		})
	})

	app.Post("/orders", AuthRequired(cfg), StrictRolesRequired("CUSTOMER"), func(c fiber.Ctx) error {
		userID, userRole := GetVerifiedIdentity(c)
		return c.JSON(fiber.Map{
			"user_id": userID,
			"role":    userRole,
		})
	})

	// 1. Missing both gateway headers and Authorization -> 401
	req := httptest.NewRequest(http.MethodPost, "/admin/products", nil)
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test failed: %v", err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("expected 401 without identity headers, got %d", resp.StatusCode)
	}

	// 2. Gateway headers with role=admin -> 200
	req = httptest.NewRequest(http.MethodPost, "/admin/products", nil)
	req.Header.Set("X-User-ID", "u-admin-1")
	req.Header.Set("X-User-Role", "admin")
	resp, err = app.Test(req)
	if err != nil {
		t.Fatalf("app.Test failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 for X-User-Role=admin, got %d", resp.StatusCode)
	}

	// 3. Gateway headers with role=SUPER_ADMIN -> 200
	req = httptest.NewRequest(http.MethodPost, "/admin/products", nil)
	req.Header.Set("X-User-ID", "u-admin-1")
	req.Header.Set("X-User-Role", "SUPER_ADMIN")
	resp, err = app.Test(req)
	if err != nil {
		t.Fatalf("app.Test failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 for X-User-Role=SUPER_ADMIN, got %d", resp.StatusCode)
	}

	// 4. Gateway headers with role=CUSTOMER on admin endpoint -> 403
	req = httptest.NewRequest(http.MethodPost, "/admin/products", nil)
	req.Header.Set("X-User-ID", "u-cust-1")
	req.Header.Set("X-User-Role", "CUSTOMER")
	resp, err = app.Test(req)
	if err != nil {
		t.Fatalf("app.Test failed: %v", err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("expected 403 for CUSTOMER on admin endpoint, got %d", resp.StatusCode)
	}

	// 5. Gateway headers with role=CUSTOMER on customer-only orders endpoint -> 200
	req = httptest.NewRequest(http.MethodPost, "/orders", nil)
	req.Header.Set("X-User-ID", "u-cust-1")
	req.Header.Set("X-User-Role", "CUSTOMER")
	resp, err = app.Test(req)
	if err != nil {
		t.Fatalf("app.Test failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 for CUSTOMER on /orders, got %d", resp.StatusCode)
	}

	// 6. Gateway headers with role=admin on customer-only orders endpoint -> 403
	req = httptest.NewRequest(http.MethodPost, "/orders", nil)
	req.Header.Set("X-User-ID", "u-admin-1")
	req.Header.Set("X-User-Role", "admin")
	resp, err = app.Test(req)
	if err != nil {
		t.Fatalf("app.Test failed: %v", err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("expected 403 for admin on customer-only /orders, got %d", resp.StatusCode)
	}
}
