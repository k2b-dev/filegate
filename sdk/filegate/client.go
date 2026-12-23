package filegate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	api "github.com/k2b-dev/filegate/v8/api/v1"
	"github.com/k2b-dev/filegate/v8/domain"
)

type Node = api.Node
type Page = api.Page
type ListingOptions = domain.ListingOptions
type WriteOptions = api.WriteOptions
type LeaseOptions = api.LeaseOptions
type Ownership = api.Ownership
type ExecutionIdentity = api.ExecutionIdentity
type DirectoryOptions = api.DirectoryOptions
type DirectoryACLs = api.DirectoryACLs
type ACL = api.ACL
type ACLEntry = api.ACLEntry
type ACLScope = api.ACLScope
type ACLTag = api.ACLTag
type ACLPermissions = api.ACLPermissions
type DirectURL = api.DirectURL
type Created = api.Created
type Upload = api.Upload
type System = api.System
type Capacity = api.Capacity

const (
	AccessACL      = api.AccessACL
	DefaultACL     = api.DefaultACL
	ACLOwner       = api.ACLOwner
	ACLUser        = api.ACLUser
	ACLOwningGroup = api.ACLOwningGroup
	ACLGroup       = api.ACLGroup
	ACLMask        = api.ACLMask
	ACLOther       = api.ACLOther
)

type Client struct {
	origin, token, execution string
	http                     *http.Client
}

type Error struct {
	Status        int
	Code, Message string
	Completed     int
	RetryAfter    time.Duration
}

func (e *Error) Error() string { return fmt.Sprintf("filegate %d %s: %s", e.Status, e.Code, e.Message) }
func transport(client *http.Client) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	clone := *client
	clone.Jar = nil
	clone.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &clone
}

func New(origin, token string, client *http.Client) (*Client, error) {
	origin = strings.TrimSuffix(origin, "/")
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || origin != u.Scheme+"://"+u.Host || token == "" {
		return nil, fmt.Errorf("filegate requires an HTTP origin and token")
	}
	return &Client{origin: origin, token: token, http: transport(client)}, nil
}

func (c *Client) WithExecution(actor ExecutionIdentity) (*Client, error) {
	n, err := domain.NormalizeExecution(&actor)
	if err != nil {
		return nil, err
	}
	value, err := json.Marshal(n)
	if err != nil {
		return nil, err
	}
	scoped := *c
	scoped.execution = string(value)
	return &scoped, nil
}

func query(p string) url.Values {
	path := api.Name(p)
	if path.PathBytes != "" {
		return url.Values{"pathBytes": {path.PathBytes}}
	}
	return url.Values{"path": {p}}
}

// Raw retains the response on non-2xx statuses. The caller closes the body.
func (c *Client) Raw(ctx context.Context, method, endpoint string, q url.Values, body io.Reader, headers http.Header) (*http.Response, error) {
	target := c.origin + "/v1/" + endpoint
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	if headers != nil {
		req.Header = headers.Clone()
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Del("X-Filegate-Execution")
	if c.execution != "" {
		req.Header.Set("X-Filegate-Execution", c.execution)
	}
	return c.http.Do(req)
}

func check(res *http.Response) error {
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return nil
	}
	var e api.Error
	_ = json.NewDecoder(res.Body).Decode(&e)
	return &Error{Status: res.StatusCode, Code: e.Error, Message: e.Message, Completed: e.Completed, RetryAfter: retryAfter(res)}
}

func response[T any](res *http.Response, err error) (T, error) {
	var v T
	if err != nil {
		return v, err
	}
	defer res.Body.Close()
	if err = check(res); err == nil && res.StatusCode != 204 {
		err = json.NewDecoder(res.Body).Decode(&v)
	}
	return v, err
}

func call[T any](ctx context.Context, c *Client, method, route string, q url.Values, body any) (T, error) {
	var r io.Reader
	var headers http.Header
	if body != nil {
		b, e := json.Marshal(body)
		if e != nil {
			var v T
			return v, e
		}
		r = bytes.NewReader(b)
		headers = http.Header{"Content-Type": {"application/json"}}
	}
	return response[T](c.Raw(ctx, method, route, q, r, headers))
}

func (c *Client) System(ctx context.Context) (System, error) {
	return call[System](ctx, c, "GET", "system", nil, nil)
}

func (c *Client) Capacity(ctx context.Context) (Capacity, error) {
	return call[Capacity](ctx, c, "GET", "capacity", nil, nil)
}

func (c *Client) Stat(ctx context.Context, p string) (Node, error) {
	return call[Node](ctx, c, "GET", "stat", query(p), nil)
}

func listing(p string, o ListingOptions) url.Values {
	q := query(p)
	if o.Sort != "" {
		q.Set("sort", o.Sort)
	}
	if o.Order != "" {
		q.Set("order", o.Order)
	}
	if o.Type != "" {
		q.Set("type", o.Type)
	}
	if o.Limit != 0 {
		q.Set("limit", strconv.Itoa(o.Limit))
	}
	if o.Offset != 0 {
		q.Set("offset", strconv.Itoa(o.Offset))
	}
	return q
}

func (c *Client) List(ctx context.Context, p string, o ListingOptions) (Page, error) {
	return call[Page](ctx, c, "GET", "entries", listing(p, o), nil)
}

func (c *Client) Search(ctx context.Context, p, term string, o ListingOptions) (Page, error) {
	q := listing(p, o)
	q.Set("q", term)
	return call[Page](ctx, c, "GET", "search", q, nil)
}

func (c *Client) Stream(ctx context.Context, p string, visit func(Node) error) error {
	q := query(p)
	q.Set("stream", "true")
	res, err := c.Raw(ctx, "GET", "entries", q, nil, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if err = check(res); err != nil {
		return err
	}
	d := json.NewDecoder(res.Body)
	for {
		var row api.StreamEntry
		if err = d.Decode(&row); err != nil {
			if err == io.EOF {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		if row.Done {
			return nil
		}
		if e := row.Failure; e != nil {
			return &Error{Code: e.Error, Message: e.Message}
		}
		if row.Entry == nil {
			return io.ErrUnexpectedEOF
		}
		if err = visit(*row.Entry); err != nil {
			return err
		}
	}
}

func (c *Client) ContentRaw(ctx context.Context, p string, headers http.Header) (*http.Response, error) {
	return c.Raw(ctx, "GET", "content", query(p), nil, headers)
}

func (c *Client) Read(ctx context.Context, p string) (io.ReadCloser, error) {
	res, err := c.ContentRaw(ctx, p, nil)
	if err != nil {
		return nil, err
	}
	if err = check(res); err != nil {
		res.Body.Close()
		return nil, err
	}
	return res.Body, nil
}

func (c *Client) Write(ctx context.Context, p string, data io.Reader, overwrite bool) (Node, error) {
	q := query(p)
	q.Set("overwrite", strconv.FormatBool(overwrite))
	return response[Node](c.Raw(ctx, "PUT", "content", q, data, nil))
}

func (c *Client) Mkdir(ctx context.Context, p string, o DirectoryOptions) (Node, error) {
	return call[Node](ctx, c, "POST", "directories", nil, api.MkdirRequest{Path: api.Name(p), DirectoryOptions: o})
}

func (c *Client) Move(ctx context.Context, p, to string) (Node, error) {
	return call[Node](ctx, c, "POST", "move", nil, api.TransferRequest{Path: api.Name(p), Target: api.Name(to)})
}

func (c *Client) Copy(ctx context.Context, p, to string, recursive bool) (Node, error) {
	return call[Node](ctx, c, "POST", "copy", nil, api.TransferRequest{Path: api.Name(p), Target: api.Name(to), Recursive: recursive})
}

func (c *Client) Remove(ctx context.Context, p string, recursive bool) error {
	q := query(p)
	q.Set("recursive", strconv.FormatBool(recursive))
	_, err := call[struct{}](ctx, c, "DELETE", "entries", q, nil)
	return err
}

func (c *Client) SetOwnership(ctx context.Context, p string, o Ownership) (Node, error) {
	return call[Node](ctx, c, "PATCH", "ownership", query(p), o)
}

func (c *Client) GetACL(ctx context.Context, p string, scope ACLScope) (ACL, error) {
	q := query(p)
	q.Set("scope", string(scope))
	return call[ACL](ctx, c, "GET", "acl", q, nil)
}

func (c *Client) SetACL(ctx context.Context, p string, scope ACLScope, a ACL) (ACL, error) {
	q := query(p)
	q.Set("scope", string(scope))
	return call[ACL](ctx, c, "PUT", "acl", q, a)
}

func (c *Client) ClearDefaultACL(ctx context.Context, p string) error {
	q := query(p)
	q.Set("scope", "default")
	_, err := call[struct{}](ctx, c, "DELETE", "acl", q, nil)
	return err
}

func (c *Client) DirectDownload(ctx context.Context, p string, o LeaseOptions) (DirectURL, error) {
	return call[DirectURL](ctx, c, "POST", "downloads/direct", nil, api.DownloadRequest{Path: api.Name(p), LeaseOptions: o})
}

func (c *Client) DirectUpload(ctx context.Context, p string, size int64, o WriteOptions, l LeaseOptions) (DirectURL, error) {
	return call[DirectURL](ctx, c, "POST", "uploads/direct", nil, api.DirectRequest{Path: api.Name(p), Size: &size, WriteOptions: o, LeaseOptions: l})
}

func (c *Client) CreateUpload(ctx context.Context, p string, size int64, o WriteOptions, l LeaseOptions) (Created, error) {
	return call[Created](ctx, c, "POST", "uploads", nil, api.DirectRequest{Path: api.Name(p), Size: &size, WriteOptions: o, LeaseOptions: l})
}

func uploadRoute(id string) string { return "uploads/" + url.PathEscape(id) }
func (c *Client) Upload(ctx context.Context, id string) (Upload, error) {
	return call[Upload](ctx, c, "GET", uploadRoute(id), nil, nil)
}

func (c *Client) Renew(ctx context.Context, id string, l LeaseOptions) (DirectURL, error) {
	return call[DirectURL](ctx, c, "POST", uploadRoute(id)+"/lease", nil, l)
}

func (c *Client) Commit(ctx context.Context, id string) (Node, error) {
	return call[Node](ctx, c, "POST", uploadRoute(id)+"/commit", nil, struct{}{})
}

func (c *Client) Abort(ctx context.Context, id string) error {
	_, err := call[struct{}](ctx, c, "DELETE", uploadRoute(id), nil, nil)
	return err
}
