package servertext

import (
	"context"
	"errors"
	"io"
	"net/http"
)

// keepBodyKey is the context key of KeepFileBody.
type keepBodyKey struct{}

// KeepFileBody returns a context for a request that downloads a file. Transport
// gives the body of a 200 answer to the caller as it is, with no size limit and
// no filter, because a filter would change the bytes of the file. The caller
// must set its own size limit and must not print the body.
//
// Transport still filters the status text, the headers, each error and the
// body of each other status.
func KeepFileBody(ctx context.Context) context.Context {
	return context.WithValue(ctx, keepBodyKey{}, true)
}

// keepsBody tells if the body of resp, the answer to req, goes to the caller as
// it is.
func keepsBody(req *http.Request, resp *http.Response) bool {
	keep, ok := req.Context().Value(keepBodyKey{}).(bool)

	return ok && keep && resp.StatusCode == http.StatusOK
}

// fileBody is the body of a file download. It filters the errors only.
type fileBody struct {
	body   io.ReadCloser
	filter *Filter
}

func (b *fileBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = b.filter.Error(err)
	}

	return n, err
}

func (b *fileBody) Close() error {
	if err := b.body.Close(); err != nil {
		return b.filter.Error(err)
	}

	return nil
}
