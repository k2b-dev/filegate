package httpadapter

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/k2b-dev/filegate/v8/domain"
)

// ExecutionHeader is accepted only on backend-authenticated operations. Direct
// transfers use the identity authenticated by their capability instead.
const ExecutionHeader = "X-Filegate-Execution"

func requestExecution(r *http.Request) (*domain.ExecutionIdentity, error) {
	values, present := r.Header[http.CanonicalHeaderKey(ExecutionHeader)]
	if !present {
		return nil, nil
	}
	if len(values) != 1 || len(values[0]) > 4096 || values[0] == "" {
		return nil, domain.ErrInvalid
	}
	var wire struct {
		UID    *uint32  `json:"uid"`
		GID    *uint32  `json:"gid"`
		Groups []uint32 `json:"groups"`
	}
	d := json.NewDecoder(strings.NewReader(values[0]))
	d.DisallowUnknownFields()
	if d.Decode(&wire) != nil || wire.UID == nil || wire.GID == nil {
		return nil, domain.ErrInvalid
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return nil, domain.ErrInvalid
	}
	return domain.NormalizeExecution(&domain.ExecutionIdentity{UID: *wire.UID, GID: *wire.GID, Groups: wire.Groups})
}
