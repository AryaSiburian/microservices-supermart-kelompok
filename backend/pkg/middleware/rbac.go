package middleware

import (
	"strings"

	"github.com/gofiber/fiber/v3"
	"github.com/nusantara-supermart/backend/pkg/response"
)

func isAdminRole(role string) bool {
	return strings.EqualFold(role, "SUPER_ADMIN") || strings.EqualFold(role, "admin")
}

func RolesRequired(allowedRoles ...string) fiber.Handler {
	return func(c fiber.Ctx) error {
		userRole, ok := c.Locals("userRole").(string)
		if !ok || userRole == "" {
			return response.Error(c, fiber.StatusForbidden, "Role access denied: unauthenticated", nil)
		}

		for _, role := range allowedRoles {
			if strings.EqualFold(role, userRole) || isAdminRole(userRole) {
				return c.Next()
			}
		}

		return response.Error(c, fiber.StatusForbidden, "Forbidden: insufficient role privileges", nil)
	}
}

// StrictRolesRequired checks exact role match without bypassing for admin/SUPER_ADMIN
func StrictRolesRequired(allowedRoles ...string) fiber.Handler {
	return func(c fiber.Ctx) error {
		userRole, ok := c.Locals("userRole").(string)
		if !ok || userRole == "" {
			return response.Error(c, fiber.StatusForbidden, "Role access denied: unauthenticated", nil)
		}

		for _, role := range allowedRoles {
			if strings.EqualFold(role, userRole) {
				return c.Next()
			}
		}

		return response.Error(c, fiber.StatusForbidden, "Forbidden: hanya pelanggan yang diizinkan untuk berbelanja", nil)
	}
}
