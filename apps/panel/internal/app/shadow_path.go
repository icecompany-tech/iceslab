package app

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/httpjson"
)

const maxReadParamLength = 100

// Fastify checks each decoded path parameter before authentication or validation.
func limitReadPathParams(ctx huma.Context, next func(huma.Context)) {
	req, w := humago.Unwrap(ctx)
	if len(req.URL.Path) > maxReadParamLength {
		for segment := range strings.SplitSeq(ctx.Operation().Path, "/") {
			if len(segment) < 3 || segment[0] != '{' {
				continue
			}
			value := ctx.Param(segment[1 : len(segment)-1])
			if len(value) > maxReadParamLength && httpjson.UTF16Length(value) > maxReadParamLength {
				writePathLengthError(w, req)
				return
			}
		}
	}
	next(ctx)
}

var percentEscape = regexp.MustCompile("%[0-9a-fA-F]{2}")

func writePathLengthError(w http.ResponseWriter, req *http.Request) {
	// find-my-way retains escaped delimiters and percent signs in the error path.
	path := percentEscape.ReplaceAllStringFunc(req.URL.EscapedPath(), func(escape string) string {
		value, _ := url.PathUnescape(escape)
		if strings.Contains("#$%&+,/:;=?@", value) {
			return escape
		}
		return value
	})
	body, err := httpjson.Marshal(struct {
		Error   string `json:"error"`
		Code    string `json:"code"`
		Message string `json:"message"`
		Status  int    `json:"statusCode"`
	}{"Bad Request", "FST_ERR_MAX_PARAM_LENGTH", "'" + path + "' is exceeding the max param length", http.StatusRequestURITooLong})
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusRequestURITooLong)
	if req.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
