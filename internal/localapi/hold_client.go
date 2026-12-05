package localapi

// Client calls of the delete hold (contracts §21.10.2).

import (
	"context"
	"net/http"
	"net/url"
)

// Hold calls GET /v1/hold.
func (c *Client) Hold(ctx context.Context) (HoldList, error) {
	var out HoldList
	err := c.do(ctx, http.MethodGet, "/v1/hold", nil, &out)
	return out, err
}

// SetHold calls PUT /v1/partners/{ref}/hold: this box's setting for the
// pairing.
func (c *Client) SetHold(ctx context.Context, ref string, v HoldValue) (HoldView, error) {
	var out HoldView
	err := c.do(ctx, http.MethodPut, "/v1/partners/"+url.PathEscape(ref)+"/hold", v, &out)
	return out, err
}

// ApproveHold calls POST /v1/partners/{ref}/hold/approve: release every
// file held for the partner at or before req.Through (the AsOf of the
// hold view the user saw).
func (c *Client) ApproveHold(ctx context.Context, ref string, req HoldApprove) (HoldActionResult, error) {
	var out HoldActionResult
	err := c.do(ctx, http.MethodPost, "/v1/partners/"+url.PathEscape(ref)+"/hold/approve", req, &out)
	return out, err
}

// FreezeHold calls POST /v1/partners/{ref}/hold/freeze (where: "here",
// "there" or "both").
func (c *Client) FreezeHold(ctx context.Context, ref, where string) (HoldView, error) {
	var out HoldView
	err := c.do(ctx, http.MethodPost, "/v1/partners/"+url.PathEscape(ref)+"/hold/freeze", HoldWhere{Where: where}, &out)
	return out, err
}

// UnfreezeHold calls POST /v1/partners/{ref}/hold/unfreeze: clears only
// this box's own flags.
func (c *Client) UnfreezeHold(ctx context.Context, ref, where string) (HoldView, error) {
	var out HoldView
	err := c.do(ctx, http.MethodPost, "/v1/partners/"+url.PathEscape(ref)+"/hold/unfreeze", HoldWhere{Where: where}, &out)
	return out, err
}

// PutBack calls POST /v1/partners/{ref}/hold/put-back (where: "here" or
// "there"; repos empty: all).
func (c *Client) PutBack(ctx context.Context, ref, where string, repos []string) (PutBackResult, error) {
	var out PutBackResult
	err := c.do(ctx, http.MethodPost, "/v1/partners/"+url.PathEscape(ref)+"/hold/put-back", HoldWhere{Where: where, Repositories: repos}, &out)
	return out, err
}

// DeleteSetPurgingFriends calls DELETE /v1/sets/{ref}?purge_friends=true:
// the definition goes, and the copies on friends are deleted through
// their hold.
func (c *Client) DeleteSetPurgingFriends(ctx context.Context, ref string) (SetDeleteResult, error) {
	var out SetDeleteResult
	err := c.do(ctx, http.MethodDelete, "/v1/sets/"+url.PathEscape(ref)+"?purge_friends=true", nil, &out)
	return out, err
}

// SetPurges calls GET /v1/set-purges.
func (c *Client) SetPurges(ctx context.Context) (SetPurgeList, error) {
	var out SetPurgeList
	err := c.do(ctx, http.MethodGet, "/v1/set-purges", nil, &out)
	return out, err
}

// PurgeSet calls POST /v1/set-purges for an orphan set (partners empty:
// every friend whose report lists it).
func (c *Client) PurgeSet(ctx context.Context, setID string, partners []string) (SetPurgeList, error) {
	var out SetPurgeList
	if partners == nil {
		partners = []string{}
	}
	err := c.do(ctx, http.MethodPost, "/v1/set-purges", SetPurgeRequest{SetID: setID, Partners: partners}, &out)
	return out, err
}

// CancelSetPurge calls DELETE /v1/set-purges/{set_id}[?partner=REF].
func (c *Client) CancelSetPurge(ctx context.Context, setID, partner string) (SetPurgeList, error) {
	var out SetPurgeList
	p := "/v1/set-purges/" + url.PathEscape(setID)
	if partner != "" {
		p += "?partner=" + url.QueryEscape(partner)
	}
	err := c.do(ctx, http.MethodDelete, p, nil, &out)
	return out, err
}
