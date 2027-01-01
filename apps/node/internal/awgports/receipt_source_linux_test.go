//go:build linux

package awgports

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"testing"
	"testing/synctest"

	"github.com/google/uuid"
)

func TestAWGPortReceiptReaderQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var source ReceiptSource
		id := uuid.UUID{15: 1}
		source.readers[0] = make(chan struct{}, 1)
		release, err := source.acquire(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan error, 1)
		wait := func(ctx context.Context) {
			done, e := source.acquire(ctx, id)
			if e == nil {
				done()
			}
			entered <- e
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go wait(ctx)
		synctest.Wait()
		if len(entered) != 0 {
			t.Fatal("contending reader bypassed lock")
		}
		cancel()
		if <-entered != context.Canceled {
			t.Fatal("queue ignored cancellation")
		}
		go wait(t.Context())
		synctest.Wait()
		if len(entered) != 0 {
			t.Fatal("cancellation released another reader")
		}
		release()
		if <-entered != nil {
			t.Fatal("queued read failed")
		}
	})
}

func TestAWGPortReceiptSealedImage(t *testing.T) {
	f, e := os.CreateTemp(t.TempDir(), "fixture")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	const original = "test-only bytes"
	if _, e := f.WriteString(original); e != nil {
		t.Fatal(e)
	}
	if _, e := f.Seek(0, 0); e != nil {
		t.Fatal(e)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(original)))
	image, e := sealedReceiptImage(f, int64(len(original)), digest)
	if e != nil {
		t.Fatal(e)
	}
	defer image.Close()
	if _, e := f.WriteAt([]byte("X"), 0); e != nil {
		t.Fatal(e)
	}
	if _, e := image.WriteAt([]byte("X"), 0); e == nil || image.Truncate(1) == nil || image.Truncate(99) == nil {
		t.Fatal("mutable receipt image")
	}
	data, e := io.ReadAll(io.NewSectionReader(image, 0, 128))
	if e != nil || string(data) != original {
		t.Fatal("changed receipt image")
	}
	if _, e := f.Seek(0, 0); e != nil {
		t.Fatal(e)
	}
	if changed, e := sealedReceiptImage(f, int64(len(original)), digest); e == nil || changed != nil {
		t.Fatal("stale pin accepted")
	}
}
