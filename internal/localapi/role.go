package localapi

import (
	"context"
	"net/http"
)

// The first-run role choice of a system install (contracts §35.7).

// RoleRequest is the body of POST /v1/role.
type RoleRequest struct {
	// Role is "device" (make this empty server a client) or "box".
	Role string `json:"role"`
}

// RoleResponse answers POST /v1/role.
type RoleResponse struct {
	// Role is the role the data directory has, or will have once bwfd
	// has restarted.
	Role string `json:"role"`
	// Restarting is true when the role changed: bwfd restarts in a few
	// seconds, and the local API and web UI are away meanwhile; the web
	// UI's sessions end, and a client's web UI listens on loopback only.
	Restarting bool `json:"restarting,omitempty"`
}

// SetRole asks for role ("device" or "box"). Only an administrator of a
// system install whose role was not fixed by --mode may make an empty
// server a client; anything else answers 409 conflict with the reason.
// An older bwfd answers 404 unknown_api.
func (c *Client) SetRole(ctx context.Context, role string) (RoleResponse, error) {
	var out RoleResponse
	err := c.do(ctx, http.MethodPost, "/v1/role", RoleRequest{Role: role}, &out)
	return out, err
}
