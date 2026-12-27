package mcpmediation

// The two tools that read what a connector's server offers as MCP resources
// (H8.3). Their names are fixed and never look like a mediation alias
// (ext_...), so a real server tool can not share one.
const (
	ListResourcesTool = "ListMcpResourcesTool"
	ReadResourceTool  = "ReadMcpResourceTool"
	// ResourceReadName stands in for the original tool name of a resource read
	// wherever a policy rule or an audit record asks for one.
	ResourceReadName = "resources/read"
)
