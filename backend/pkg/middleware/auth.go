package middleware

import (
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	"github.com/nusantara-supermart/backend/pkg/config"
	"github.com/nusantara-supermart/backend/pkg/response"
)

type JWTClaims struct {
	UserID string   `json:"user_id"`
	Email  string   `json:"email"`
	Role   string   `json:"role"`
	Roles  []string `json:"roles"`
	jwt.RegisteredClaims
}

func GenerateToken(userID, email, role string, cfg *config.Config) (string, error) {
	duration, err := time.ParseDuration(cfg.JWTExpiry)
	if err != nil {
		duration = 24 * time.Hour
	}

	claims := JWTClaims{
		UserID: userID,
		Email:  email,
		Role:   role,
		Roles:  []string{role},
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID,
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(duration)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			Issuer:    "nusantara-supermart",
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	token.Header["kid"] = "supermart-hs256"
	return token.SignedString([]byte(cfg.JWTSecret))
}

// GetVerifiedIdentity extracts the gateway-propagated identity context (X-User-ID, X-User-Role)
// from Fiber locals (or directly from internal gateway headers) without calling auth-service.
func GetVerifiedIdentity(c fiber.Ctx) (string, string) {
	userID, _ := c.Locals("userID").(string)
	userRole, _ := c.Locals("userRole").(string)
	if userID == "" {
		userID = strings.TrimSpace(c.Get("X-User-ID"))
	}
	if userRole == "" {
		userRole = strings.TrimSpace(c.Get("X-User-Role"))
	}
	return userID, userRole
}

func AuthRequired(cfg *config.Config) fiber.Handler {
	return func(c fiber.Ctx) error {
		// Prioritaskan konteks identitas terverifikasi yang dipropagasi oleh API Gateway (KrakenD)
		// di balik jaringan privat Docker melalui header X-User-ID dan X-User-Role.
		if userID := strings.TrimSpace(c.Get("X-User-ID")); userID != "" {
			c.Locals("userID", userID)
			c.Locals("userRole", strings.TrimSpace(c.Get("X-User-Role")))
			return c.Next()
		}

		// Fallback untuk permintaan internal/direct yang masih mengirim header Authorization Bearer.
		authHeader := c.Get("Authorization")
		if authHeader == "" {
			return response.Error(c, fiber.StatusUnauthorized, "missing verified identity context", nil)
		}

		parts := strings.Split(authHeader, " ")
		if len(parts) != 2 || strings.ToLower(parts[0]) != "bearer" {
			return response.Error(c, fiber.StatusUnauthorized, "Invalid Authorization header format. Expected Bearer <token>", nil)
		}

		tokenString := parts[1]
		claims := &JWTClaims{}

		token, err := jwt.ParseWithClaims(tokenString, claims, func(token *jwt.Token) (interface{}, error) {
			return []byte(cfg.JWTSecret), nil
		})

		if err != nil || !token.Valid {
			return response.Error(c, fiber.StatusUnauthorized, "Invalid or expired token", nil)
		}

		userID := claims.UserID
		if userID == "" {
			userID = claims.Subject
		}
		if userID == "" {
			return response.Error(c, fiber.StatusUnauthorized, "missing verified identity context", nil)
		}

		c.Locals("userID", userID)
		c.Locals("userEmail", claims.Email)
		c.Locals("userRole", claims.Role)

		return c.Next()
	}
}

// OptionalAuth attaches user info if gateway identity headers or token are valid, but allows unauthenticated requests
func OptionalAuth(cfg *config.Config) fiber.Handler {
	return func(c fiber.Ctx) error {
		if userID := strings.TrimSpace(c.Get("X-User-ID")); userID != "" {
			c.Locals("userID", userID)
			c.Locals("userRole", strings.TrimSpace(c.Get("X-User-Role")))
			return c.Next()
		}

		authHeader := c.Get("Authorization")
		if authHeader == "" {
			return c.Next()
		}

		parts := strings.Split(authHeader, " ")
		if len(parts) == 2 && strings.ToLower(parts[0]) == "bearer" {
			claims := &JWTClaims{}
			token, err := jwt.ParseWithClaims(parts[1], claims, func(token *jwt.Token) (interface{}, error) {
				return []byte(cfg.JWTSecret), nil
			})
			if err == nil && token.Valid {
				userID := claims.UserID
				if userID == "" {
					userID = claims.Subject
				}
				c.Locals("userID", userID)
				c.Locals("userEmail", claims.Email)
				c.Locals("userRole", claims.Role)
			}
		}

		return c.Next()
	}
}
