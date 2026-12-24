package httpadapter

import (
	"context"
	"net/http"
	"net/url"
	"slices"

	api "github.com/k2b-dev/filegate/v8/api/v1"
	"github.com/k2b-dev/filegate/v8/domain"
)

func (h *Handler) files(w http.ResponseWriter, r *http.Request, root *domain.Root, release, closeWorker func()) error {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return domain.ErrInvalid
	}
	keys := []string{"path", "pathBytes"}
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/entries", "GET /v1/search":
		keys = append(keys, "limit", "offset", "sort", "order", "type")
		if r.URL.Path == "/v1/search" {
			keys = append(keys, "q")
		} else {
			keys = append(keys, "stream")
		}
	case "DELETE /v1/entries":
		keys = append(keys, "recursive")
	case "PUT /v1/content":
		keys = append(keys, "overwrite")
	case "GET /v1/acl", "PUT /v1/acl", "DELETE /v1/acl":
		keys = append(keys, "scope")
	case "POST /v1/directories", "POST /v1/move", "POST /v1/copy", "GET /v1/capacity":
		keys = nil
	}
	for key, vs := range q {
		if len(vs) != 1 || !slices.Contains(keys, key) || vs[0] == "" {
			return domain.ErrInvalid
		}
		if (key == "overwrite" || key == "recursive" || key == "stream") && vs[0] != "true" && vs[0] != "false" {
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
		return h.list(w, r, root, p, q, func() { release(); closeWorker() })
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
			if body.Recursive {
				return domain.ErrInvalid
			}
			v, err = root.Move(src, dest)
		} else {
			ctx, cancel := context.WithTimeout(r.Context(), h.opts.Limits.MutationTime)
			defer cancel()
			v, err = root.Copy(ctx, src, dest, body.Recursive)
		}
	case "DELETE /v1/entries":
		ctx, cancel := context.WithTimeout(r.Context(), h.opts.Limits.MutationTime)
		defer cancel()
		err = root.Remove(ctx, p, q.Get("recursive") == "true")
		code = 204
	case "GET /v1/stat":
		v, err = root.Stat(p)
	case "GET /v1/capacity":
		var c api.Capacity
		_, c.Bytes, c.Available, err = root.Files.Capacity()
		v = c
	case "GET /v1/content", "HEAD /v1/content":
		return h.content(w, r, root, p, closeWorker)
	case "PUT /v1/content":
		opts := domain.WriteOptions{Overwrite: q.Get("overwrite") == "true"}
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
