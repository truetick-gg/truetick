package cluster

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"testing"
)

// fakeFileStore implements LocalFileStore for DownloadFile tests.
type fakeFileStore struct{ data map[string][]byte }

func (f fakeFileStore) List(string, string) ([]FileEntry, error)  { return nil, nil }
func (f fakeFileStore) Read(string, string) ([]byte, bool, error) { return nil, false, nil }
func (f fakeFileStore) Write(string, string, []byte) error        { return nil }
func (f fakeFileStore) Create(string, string, []byte) error       { return nil }
func (f fakeFileStore) Delete(string, string) error               { return nil }
func (f fakeFileStore) WriteStream(string, string, io.Reader, int64, int64) (int64, error) {
	return 0, nil
}
func (f fakeFileStore) Open(serverID, path string) (io.ReadCloser, int64, error) {
	b := f.data[serverID+"/"+path]
	return io.NopCloser(bytes.NewReader(b)), int64(len(b)), nil
}
func (f fakeFileStore) Rename(string, string, string) error               { return nil }
func (f fakeFileStore) Mkdir(string, string) error                        { return nil }
func (f fakeFileStore) Copy(string, string, string, int64) (int64, error) { return 0, nil }
func (f fakeFileStore) Stat(string, string) (StatResult, error)           { return StatResult{}, nil }

func TestLocalNodeMutations(t *testing.T) {
	fs := &recordingFileStore{}
	n := &localNode{files: fs}
	if err := n.RenamePath(context.Background(), "s1", "a", "b"); err != nil {
		t.Fatal(err)
	}
	if err := n.Mkdir(context.Background(), "s1", "d"); err != nil {
		t.Fatal(err)
	}
	if _, err := n.CopyPath(context.Background(), "s1", "a", "c", 100); err != nil {
		t.Fatal(err)
	}
	if fs.rename != "a->b" || fs.mkdir != "d" || fs.copy != "a->c@100" {
		t.Fatalf("delegation: %+v", fs)
	}
}

type recordingFileStore struct {
	rename, mkdir, copy string
}

func (f *recordingFileStore) List(string, string) ([]FileEntry, error)  { return nil, nil }
func (f *recordingFileStore) Read(string, string) ([]byte, bool, error) { return nil, false, nil }
func (f *recordingFileStore) Write(string, string, []byte) error        { return nil }
func (f *recordingFileStore) Create(string, string, []byte) error       { return nil }
func (f *recordingFileStore) Delete(string, string) error               { return nil }
func (f *recordingFileStore) WriteStream(string, string, io.Reader, int64, int64) (int64, error) {
	return 0, nil
}
func (f *recordingFileStore) Open(string, string) (io.ReadCloser, int64, error) { return nil, 0, nil }
func (f *recordingFileStore) Rename(_, from, to string) error {
	f.rename = from + "->" + to
	return nil
}
func (f *recordingFileStore) Mkdir(_, p string) error { f.mkdir = p; return nil }
func (f *recordingFileStore) Copy(_, from, to string, max int64) (int64, error) {
	f.copy = fmt.Sprintf("%s->%s@%d", from, to, max)
	return 0, nil
}
func (f *recordingFileStore) Stat(string, string) (StatResult, error) { return StatResult{}, nil }

func TestLocalNodeDownloadFile(t *testing.T) {
	want := []byte("hello log contents")
	n := &localNode{files: fakeFileStore{data: map[string][]byte{"s1/logs/latest.log": want}}}
	var buf bytes.Buffer
	if err := n.DownloadFile(context.Background(), "s1", "logs/latest.log", &buf); err != nil {
		t.Fatalf("DownloadFile: %v", err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("got %q, want %q", buf.Bytes(), want)
	}
}
