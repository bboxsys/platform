package user

// Formal role constants (singular form). New code should always use these.
const (
	RoleAdministrator = "administrator"
	RoleUser          = "user"
	RoleViewer        = "viewer"
)

// legacyRoleMap maps legacy plural role names to their canonical singular form.
var legacyRoleMap = map[string]string{
	"administrators": RoleAdministrator,
	"users":          RoleUser,
	"viewers":        RoleViewer,
}

// AllRoles returns the canonical role names.
func AllRoles() []string {
	return []string{RoleAdministrator, RoleUser, RoleViewer}
}

// HasRole checks whether the given roles slice contains the target role.
// It accepts both canonical singular forms and legacy plural forms.
func HasRole(roles []string, target string) bool {
	for _, r := range roles {
		if r == target {
			return true
		}
		// Check if this is a legacy plural that maps to the target
		if canonical, ok := legacyRoleMap[r]; ok && canonical == target {
			return true
		}
	}
	return false
}

// ReadOnly reports whether the roles make an identity a viewer, one that
// reads and writes nothing: it holds the viewer role and neither the user
// nor the administrator role. An identity with no role is not one: agents
// and services have none, and their rights are their grants and their NATS
// permissions. client.Auth.Bearer is where the rule is kept.
func ReadOnly(roles []string) bool {
	return HasRole(roles, RoleViewer) && !HasRole(roles, RoleUser) && !HasRole(roles, RoleAdministrator)
}

// IsValidRole returns true if the role is a known canonical role name.
func IsValidRole(role string) bool {
	for _, r := range AllRoles() {
		if r == role {
			return true
		}
	}
	return false
}
