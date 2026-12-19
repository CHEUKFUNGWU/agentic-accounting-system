// Package mcpserver implements the MCP tool definitions shared by every
// position, mirroring backend/app/mcp_server.py's shared implementations
// and mcp_roles.py's tool bodies.
//
// P4 (ADR-0002 §3), as built: one implementation per tool over the Store
// seam and the pure domain, structured errors carrying the reference's
// exact message prefixes (ADR-0001 D1's versioned contract), the frozen
// tool metadata (names, descriptions, input schemas — captured from the
// reference's FastMCP list_tools into schemas.go), and the session/
// result plumbing the surfaces share. The go-sdk adapter itself — the
// streamable-HTTP mount, the per-position wall, credential resolution and
// the per-call audit — lives in internal/mcproles, which registers these
// implementations; this package deliberately imports no SDK.
package mcpserver
