package village

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
)

// UploadProgress follows one publish while its bytes leave this computer, and
// can end it. An error it returns ends the publish with that error.
type UploadProgress interface {
	// UploadStarts is called before the first byte, with the size of the whole
	// publish and of one part. part is zero for a publish sent as one request. A
	// publish that has to start over calls it again.
	UploadStarts(total, part int64) error
	// UploadSends is called before the bytes up to done are handed to the
	// connection. They leave only when it returns nil.
	UploadSends(done int64) error
	// UploadPublishes is called before the step that completes the publish: the
	// last bytes of one request, or the request that completes an upload in
	// parts. Until it returns nil Village holds nothing it can publish, and from
	// then on it may have published, whether or not it answers.
	UploadPublishes() error
	// UploadRests is called after a try failed and before the wait for the next
	// one. kept is how many bytes do not have to be sent again.
	UploadRests(kept int64) error
}

type uploadProgressKey struct{}

// ContextWithUploadProgress makes a publish sent on ctx report to progress.
func ContextWithUploadProgress(ctx context.Context, progress UploadProgress) context.Context {
	return context.WithValue(ctx, uploadProgressKey{}, progress)
}

// uploadProgressFrom is the progress ctx carries, or one that lets everything
// through.
func uploadProgressFrom(ctx context.Context) UploadProgress {
	if progress, ok := ctx.Value(uploadProgressKey{}).(UploadProgress); ok {
		return progress
	}
	return unfollowedUpload{}
}

type unfollowedUpload struct{}

func (unfollowedUpload) UploadStarts(int64, int64) error { return nil }
func (unfollowedUpload) UploadSends(int64) error         { return nil }
func (unfollowedUpload) UploadPublishes() error          { return nil }
func (unfollowedUpload) UploadRests(int64) error         { return nil }

// uploadFollower gives one try's request its body and remembers a refusal of
// progress. The connection reports a refused read as its own network error,
// which would otherwise be retried.
type uploadFollower struct {
	payload []byte
	// starts is called each time the body is opened, and sends before each
	// chunk, with how much of the payload is then sent.
	starts func() error
	sends  func(sent int64) error

	mu      sync.Mutex
	refusal error
}

func (f *uploadFollower) refuse(err error) error {
	if err != nil {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.refusal = err
	}
	return err
}

// refused is the error progress ended the try with, or nil.
func (f *uploadFollower) refused() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refusal
}

func (f *uploadFollower) open() (io.ReadCloser, error) {
	if err := f.refuse(f.starts()); err != nil {
		return nil, err
	}
	return &followedBody{follower: f, left: f.payload}, nil
}

// followedBody asks progress before it gives out each chunk.
type followedBody struct {
	follower *uploadFollower
	left     []byte
}

func (b *followedBody) Read(p []byte) (int, error) {
	if len(b.left) == 0 {
		return 0, io.EOF
	}
	n := min(len(p), len(b.left))
	if n == 0 {
		return 0, nil
	}
	if err := b.follower.refuse(b.follower.sends(int64(len(b.follower.payload) - len(b.left) + n))); err != nil {
		return 0, err
	}
	copy(p, b.left[:n])
	b.left = b.left[n:]
	return n, nil
}

func (b *followedBody) Close() error { return nil }

// followWhole gives the request a body that is a whole publish. asked is set when
// its last bytes are let go.
func followWhole(req *http.Request, payload []byte, asked *atomic.Bool) (*uploadFollower, error) {
	progress, total := uploadProgressFrom(req.Context()), int64(len(payload))
	return follow(req, &uploadFollower{
		payload: payload,
		starts:  func() error { return progress.UploadStarts(total, 0) },
		sends: func(sent int64) error {
			if sent == total {
				if err := progress.UploadPublishes(); err != nil {
					return err
				}
				asked.Store(true)
				return nil
			}
			return progress.UploadSends(sent)
		},
	})
}

// followPart gives the request a body that is one part. before is how many bytes
// the parts ahead of it hold.
func followPart(req *http.Request, payload []byte, before int64) (*uploadFollower, error) {
	progress := uploadProgressFrom(req.Context())
	return follow(req, &uploadFollower{
		payload: payload,
		starts:  func() error { return nil },
		sends:   func(sent int64) error { return progress.UploadSends(before + sent) },
	})
}

// follow opens the follower's body for the request. The connection can ask for
// the body again, for example when a pooled connection was already closed, and
// the count then starts over.
func follow(req *http.Request, follower *uploadFollower) (*uploadFollower, error) {
	body, err := follower.open()
	if err != nil {
		return nil, err
	}
	req.Body, req.GetBody, req.ContentLength = body, follower.open, int64(len(follower.payload))
	return follower, nil
}
