package authz

var (
	MCPRead   = Permission{Resource: "mcp", Action: ActionRead}
	MCPManage = Permission{Resource: "mcp", Action: ActionSensitiveWrite}
)

func init() {
	RegisterResource(ResourceDefinition{Resource: "mcp", LabelKey: "MCP Management", Actions: []ActionDefinition{
		{Action: ActionRead, LabelKey: "View MCP servers", DescriptionKey: "View MCP server settings without credentials.", DefaultRoles: []string{BuiltInRoleAdmin}},
		{Action: ActionSensitiveWrite, LabelKey: "Manage MCP servers", DescriptionKey: "Create, edit and remove MCP servers after verification.", DefaultRoles: []string{BuiltInRoleAdmin}},
	}})
}
