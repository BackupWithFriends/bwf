package web

import (
	"net/http"
	"strings"
)

// friendRenamePost renames a friend on this server (contracts §33): the
// friend page's "Name" form. The friend's own name for itself is not
// changed; the id and so the page's address stay.
func (s *Server) friendRenamePost(w http.ResponseWriter, r *http.Request, c *reqCtx) {
	id, ok := s.friendID(w, r)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		s.renderFriend(w, r, c, id, http.StatusBadRequest, "Name: type a name for this friend.")
		return
	}
	ctx, cancel := apiCtx(r, apiDefault)
	defer cancel()
	pt, err := s.api.RenamePartner(ctx, id, name)
	if err != nil {
		status, msg := apiMessage(err)
		s.renderFriend(w, r, c, id, status, "Name: "+msg)
		return
	}
	s.flash(c, "This friend is now called "+pt.Name+".")
	s.redirect(w, r, "/friends/"+id)
}
