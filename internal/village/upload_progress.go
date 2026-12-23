package village

import (
	"context"
	"io"
	"net/http"
	"sync"
)

// UploadProgress follows one publish while its bytes leave this computer, and
// can end it. An error it returns ends the publish with that error.
type UploadProgress interface {
	// UploadStarts is called before each try, with the size of the request.
	UploadStarts(total int64) error
	// UploadSends is called before the bytes up to done are handed to the
	// connection. They leave only when it returns nil, so a publish refused at
	// the last bytes never reaches Village as a complete request.
	UploadSends(done int64) error
	// UploadRests is called after a try failed and before the wait for the
	// next one.
	UploadRests() error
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

func (unfollowedUpload) UploadStarts(int64) error { return nil }
func (unfollowedUpload) UploadSends(int64) error  { return nil }
func (unfollowedUpload) UploadRests() error       { return nil }

// uploadFollower gives one try's request its body and remembers a refusal of
// progress. The connection reports a refused read as its own network error,
// which would otherwise be retried.
type uploadFollower struct {
	payload  []byte
	progress UploadProgress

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
	if err := f.refuse(f.progress.UploadStarts(int64(len(f.payload)))); err != nil {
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
	if err := b.follower.refuse(b.follower.progress.UploadSends(int64(len(b.follower.payload) - len(b.left) + n))); err != nil {
		return 0, err
	}
	copy(p, b.left[:n])
	b.left = b.left[n:]
	return n, nil
}

func (b *followedBody) Close() error { return nil }

// followBody gives the request a body that reports to the context's progress.
// The connection can ask for the body again, for example when a pooled
// connection was already closed, and the count then starts over.
func followBody(req *http.Request, payload []byte) (*uploadFollower, error) {
	follower := &uploadFollower{payload: payload, progress: uploadProgressFrom(req.Context())}
	body, err := follower.open()
	if err != nil {
		return nil, err
	}
	req.Body, req.GetBody, req.ContentLength = body, follower.open, int64(len(payload))
	return follower, nil
}
