package types

import (
	"strings"
	"time"

	"gorm.io/gorm"
)

// Knowledge-base access modes. A workspace-visible KB keeps today's behavior:
// every member of the owning workspace can read it and the existing role and
// ownership guards gate writes. A restricted KB is visible only to the
// workspace's Admin/Owner, its creator, and members holding an explicit grant.
const (
	KBAccessModeWorkspace  = "workspace"
	KBAccessModeRestricted = "restricted"
)

// NormalizeKBAccessMode maps unknown values to the workspace default so a row
// written by an older build never accidentally hides a knowledge base.
func NormalizeKBAccessMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), KBAccessModeRestricted) {
		return KBAccessModeRestricted
	}
	return KBAccessModeWorkspace
}

// KnowledgeBaseGrant is one member's explicit permission on a restricted
// knowledge base. The scope is the owning workspace; a grant never crosses
// tenants (cross-tenant access keeps using organization shares).
type KnowledgeBaseGrant struct {
	ID              string         `json:"id"                gorm:"type:varchar(36);primaryKey"`
	KnowledgeBaseID string         `json:"knowledge_base_id" gorm:"type:varchar(36);not null;index"`
	TenantID        uint64         `json:"tenant_id"         gorm:"not null;index"`
	UserID          string         `json:"user_id"           gorm:"column:user_id;type:varchar(36);not null;index"`
	Permission      OrgMemberRole  `json:"permission"  gorm:"type:varchar(32);not null;default:'viewer'"`
	CreatedBy       string         `json:"created_by"        gorm:"type:varchar(36);not null;default:''"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	DeletedAt       gorm.DeletedAt `json:"-" gorm:"index"`
}

// TableName returns the table name for GORM.
func (KnowledgeBaseGrant) TableName() string {
	return "kb_grants"
}

// Normalize validates and lowercases the permission level. An empty level is
// rejected by callers; Normalize leaves it empty so IsValid can do the check.
func (g *KnowledgeBaseGrant) Normalize() {
	if g == nil {
		return
	}
	g.ID = strings.TrimSpace(g.ID)
	g.KnowledgeBaseID = strings.TrimSpace(g.KnowledgeBaseID)
	g.UserID = strings.TrimSpace(g.UserID)
	g.Permission = OrgMemberRole(strings.ToLower(strings.TrimSpace(string(g.Permission))))
}
