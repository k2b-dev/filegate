package httpadapter

import (
	api "github.com/k2b-dev/filegate/v8/api/v1"
	"github.com/k2b-dev/filegate/v8/domain"
	"net/http"
	"net/url"
	"strconv"
)

func (h *Handler) files(w http.ResponseWriter, r *http.Request, root *domain.Root) error {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return domain.ErrInvalid
	}
	for _, vs := range q {
		if len(vs) != 1 {
			return domain.ErrInvalid
		}
	}
	p, err := (api.Path{Path: q.Get("path"), PathBytes: q.Get("pathBytes")}).Decode()
	if err != nil {
		return err
	}
	scope := domain.ACLScope(q.Get("scope"))
	var v any
	code := 200
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/entries", "GET /v1/search":
		return h.list(w, r, root, p, q)
	case "POST /v1/move", "POST /v1/copy":
		var body api.TransferRequest
		if err = h.decode(w, r, &body); err != nil {
			return err
		}
		src, e := body.Decode()
		if e != nil {
			return e
		}
		dest, e := body.Target.Decode()
		if e != nil {
			return e
		}
		if r.URL.Path == "/v1/move" {
			v, err = root.Move(src, dest)
		} else {
			v, err = root.Copy(r.Context(), src, dest, body.Recursive)
		}
	case "DELETE /v1/entries":
		rec := q.Get("recursive")
		if rec != "" && rec != "true" && rec != "false" {
			return domain.ErrInvalid
		}
		err = root.Remove(r.Context(), p, rec == "true")
		code = 204
	case "GET /v1/stat":
		v, err = root.Stat(p)
	case "GET /v1/capacity":
		var c api.Capacity
		_, c.Bytes, c.Available, err = root.Files.Capacity()
		v = c
	case "GET /v1/content", "HEAD /v1/content":
		return h.content(w, r, root, p)
	case "PUT /v1/content":
		var opts domain.WriteOptions
		if q.Has("overwrite") {
			opts.Overwrite, err = strconv.ParseBool(q.Get("overwrite"))
			if err != nil {
				return domain.ErrInvalid
			}
		}
		return h.put(w, r, root, p, r.ContentLength, opts)
	case "POST /v1/directories":
		var body api.MkdirRequest
		if err = h.decode(w, r, &body); err != nil {
			return err
		}
		if p, err = body.Decode(); err != nil {
			return err
		}
		v, err = root.Mkdir(p, body.DirectoryOptions)
		code = 201
	case "PATCH /v1/ownership":
		var o api.Ownership
		if err = h.decode(w, r, &o); err != nil {
			return err
		}
		v, err = root.SetOwnership(p, &o)
	case "GET /v1/acl":
		v, err = root.GetACL(p, scope)
	case "PUT /v1/acl":
		var a api.ACL
		if err = h.decode(w, r, &a); err != nil {
			return err
		}
		v, err = root.SetACL(p, scope, a)
	case "DELETE /v1/acl":
		if scope != api.DefaultACL {
			return domain.ErrInvalid
		}
		err = root.ClearDefaultACL(p)
		code = 204
	default:
		return failure{404, "not_found"}
	}
	if err != nil {
		return err
	}
	send(w, code, v)
	return nil
}
