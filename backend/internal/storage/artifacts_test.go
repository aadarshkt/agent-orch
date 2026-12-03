package storage

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

var ctx = context.Background()

func summary(items []Info) [][3]any {
	var out [][3]any
	for _, i := range items {
		out = append(out, [3]any{i.NodeID, i.Filename, i.Size})
	}
	return out
}

// ── local ────────────────────────────────────────────────────────────────

func TestLocalUploadThenDownload(t *testing.T) {
	store := NewLocalStore(t.TempDir())
	url, err := store.Upload(ctx, "t1", "coder", "report.md", []byte("# hi"))
	if err != nil || url != "/workflows/t1/artifacts/coder/report.md" {
		t.Fatalf("url = %q, err = %v", url, err)
	}
	if _, err := os.Stat(filepath.Join(store.Root, "t1", "coder", "report.md")); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Download(ctx, "t1", "coder", "report.md"); err != nil || string(got) != "# hi" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestLocalUploadReplaces(t *testing.T) {
	store := NewLocalStore(t.TempDir())
	store.Upload(ctx, "t1", "coder", "report.md", []byte("old"))
	store.Upload(ctx, "t1", "coder", "report.md", []byte("new"))
	got, _ := store.Download(ctx, "t1", "coder", "report.md")
	items, _ := store.List(ctx, "t1", "")
	if string(got) != "new" || len(items) != 1 {
		t.Fatalf("got %q, %d items", got, len(items))
	}
}

func TestLocalDownloadMissing(t *testing.T) {
	store := NewLocalStore(t.TempDir())
	if _, err := store.Download(ctx, "t1", "coder", "nope.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestLocalListWholeRunAndOneNode(t *testing.T) {
	store := NewLocalStore(t.TempDir())
	store.Upload(ctx, "t1", "reviewer", "verdict.json", []byte("{}"))
	store.Upload(ctx, "t1", "coder", "b.md", []byte("bb"))
	store.Upload(ctx, "t1", "coder", "a.md", []byte("a"))
	store.Upload(ctx, "t2", "coder", "other.md", []byte("x"))

	items, err := store.List(ctx, "t1", "")
	if err != nil {
		t.Fatal(err)
	}
	want := [][3]any{{"coder", "a.md", int64(1)}, {"coder", "b.md", int64(2)}, {"reviewer", "verdict.json", int64(2)}}
	if got := summary(items); !reflect.DeepEqual(got, want) {
		t.Fatalf("items = %v", got)
	}
	for _, i := range items {
		if i.ThreadID != "t1" || i.LastModified == "" {
			t.Fatalf("item = %+v", i)
		}
	}
	one, _ := store.List(ctx, "t1", "reviewer")
	if len(one) != 1 || one[0].Filename != "verdict.json" {
		t.Fatalf("one node = %+v", one)
	}
}

func TestLocalListUnknownRunIsEmpty(t *testing.T) {
	store := NewLocalStore(t.TempDir())
	for _, node := range []string{"", "coder"} {
		if items, err := store.List(ctx, "missing", node); err != nil || len(items) != 0 {
			t.Fatalf("items = %v, err = %v", items, err)
		}
	}
}

func TestLocalRejectsPathsThatEscape(t *testing.T) {
	store := NewLocalStore(t.TempDir())
	for _, args := range [][3]string{
		{"..", "n", "f"}, {"t", "../n", "f"}, {"t", "n", "../../etc/passwd"},
		{"t", "n", "a/b"}, {"t", "n", ""}, {"t", "n", "a\\b"},
	} {
		if _, err := store.Upload(ctx, args[0], args[1], args[2], []byte("x")); err == nil {
			t.Errorf("Upload%v should be refused", args)
		}
	}
	if _, err := store.List(ctx, "..", ""); err == nil {
		t.Error("List(..) should be refused")
	}
}

func TestLocalDefaultRootIsUnderWorkspaceRoot(t *testing.T) {
	root := t.TempDir()
	t.Setenv("WORKSPACE_ROOT", root)
	if got := NewLocalStore("").Root; got != filepath.Join(root, "artifacts") {
		t.Fatalf("root = %q", got)
	}
}

// ── S3, against a fake client ────────────────────────────────────────────

type apiError struct{ code string }

func (e apiError) Error() string                 { return e.code }
func (e apiError) ErrorCode() string             { return e.code }
func (e apiError) ErrorMessage() string          { return e.code }
func (e apiError) ErrorFault() smithy.ErrorFault { return smithy.FaultClient }

type fakeS3 struct {
	puts     []*s3.PutObjectInput
	bodies   []string
	gets     []*s3.GetObjectInput
	getBody  string
	getErr   error
	headErr  error
	pages    []*s3.ListObjectsV2Output
	listed   []*s3.ListObjectsV2Input
	presigns []*s3.GetObjectInput
	expiry   time.Duration
}

func (f *fakeS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	body, _ := io.ReadAll(in.Body)
	f.puts, f.bodies = append(f.puts, in), append(f.bodies, string(body))
	return &s3.PutObjectOutput{}, nil
}

func (f *fakeS3) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	f.gets = append(f.gets, in)
	if f.getErr != nil {
		return nil, f.getErr
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(strings.NewReader(f.getBody))}, nil
}

func (f *fakeS3) HeadObject(_ context.Context, _ *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	return &s3.HeadObjectOutput{}, f.headErr
}

func (f *fakeS3) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	f.listed = append(f.listed, in)
	if len(f.pages) == 0 {
		return &s3.ListObjectsV2Output{}, nil
	}
	page := f.pages[0]
	f.pages = f.pages[1:]
	if len(f.pages) > 0 {
		page.IsTruncated = aws.Bool(true)
		page.NextContinuationToken = aws.String("next")
	}
	return page, nil
}

func (f *fakeS3) PresignGetObject(_ context.Context, in *s3.GetObjectInput, opts ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error) {
	f.presigns = append(f.presigns, in)
	var o s3.PresignOptions
	for _, opt := range opts {
		opt(&o)
	}
	f.expiry = o.Expires
	return &v4.PresignedHTTPRequest{URL: "https://signed"}, nil
}

func s3Store(fake *fakeS3) *S3Store {
	return &S3Store{Bucket: "bucket", URLExpiry: time.Hour, client: fake, presign: fake}
}

func TestS3UploadPutsObjectUnderRunAndNode(t *testing.T) {
	fake := &fakeS3{}
	url, err := s3Store(fake).Upload(ctx, "t1", "coder", "report.md", []byte("# hi"))
	if err != nil || url != "s3://bucket/t1/coder/report.md" {
		t.Fatalf("url = %q, err = %v", url, err)
	}
	put := fake.puts[0]
	if *put.Bucket != "bucket" || *put.Key != "t1/coder/report.md" || fake.bodies[0] != "# hi" {
		t.Fatalf("put = %+v", put)
	}
}

func TestS3DownloadReadsBody(t *testing.T) {
	fake := &fakeS3{getBody: "# hi"}
	got, err := s3Store(fake).Download(ctx, "t1", "coder", "report.md")
	if err != nil || string(got) != "# hi" || *fake.gets[0].Key != "t1/coder/report.md" {
		t.Fatalf("got %q, err = %v", got, err)
	}
}

func TestS3DownloadMissing(t *testing.T) {
	_, err := s3Store(&fakeS3{getErr: &types.NoSuchKey{}}).Download(ctx, "t1", "coder", "report.md")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestS3DownloadOtherErrorsPropagate(t *testing.T) {
	_, err := s3Store(&fakeS3{getErr: apiError{"AccessDenied"}}).Download(ctx, "t1", "coder", "report.md")
	if err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestS3ListPagesAndParsesKeys(t *testing.T) {
	when := time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)
	fake := &fakeS3{pages: []*s3.ListObjectsV2Output{
		{Contents: []types.Object{{Key: aws.String("t1/reviewer/verdict.json"), Size: aws.Int64(2), LastModified: &when}}},
		{Contents: []types.Object{
			{Key: aws.String("t1/coder/report.md"), Size: aws.Int64(4), LastModified: &when},
			{Key: aws.String("t1/stray-object"), Size: aws.Int64(1)},
		}},
		{},
	}}
	items, err := s3Store(fake).List(ctx, "t1", "")
	if err != nil {
		t.Fatal(err)
	}
	if *fake.listed[0].Prefix != "t1/" || len(fake.listed) != 3 {
		t.Fatalf("listed = %d calls, prefix %q", len(fake.listed), *fake.listed[0].Prefix)
	}
	want := [][3]any{{"coder", "report.md", int64(4)}, {"reviewer", "verdict.json", int64(2)}}
	if got := summary(items); !reflect.DeepEqual(got, want) {
		t.Fatalf("items = %v", got)
	}
	if items[0].LastModified != when.Format(time.RFC3339Nano) {
		t.Fatalf("last modified = %q", items[0].LastModified)
	}
}

func TestS3ListOneNodeUsesItsPrefix(t *testing.T) {
	fake := &fakeS3{}
	s3Store(fake).List(ctx, "t1", "coder")
	if *fake.listed[0].Prefix != "t1/coder/" {
		t.Fatalf("prefix = %q", *fake.listed[0].Prefix)
	}
}

func TestS3URLIsPresigned(t *testing.T) {
	fake := &fakeS3{}
	url, err := s3Store(fake).URL(ctx, "t1", "coder", "report.md")
	if err != nil || url != "https://signed" {
		t.Fatalf("url = %q, err = %v", url, err)
	}
	if *fake.presigns[0].Key != "t1/coder/report.md" || fake.expiry != time.Hour {
		t.Fatalf("presign key %q, expiry %v", *fake.presigns[0].Key, fake.expiry)
	}
}

func TestS3Exists(t *testing.T) {
	if ok, err := s3Store(&fakeS3{}).Exists(ctx, "t1", "coder", "report.md"); !ok || err != nil {
		t.Fatalf("ok = %v, err = %v", ok, err)
	}
	if ok, err := s3Store(&fakeS3{headErr: apiError{"NotFound"}}).Exists(ctx, "t1", "coder", "report.md"); ok || err != nil {
		t.Fatalf("ok = %v, err = %v", ok, err)
	}
}

func TestS3RejectsPathsThatEscape(t *testing.T) {
	fake := &fakeS3{}
	if _, err := s3Store(fake).Upload(ctx, "t1", "coder", "../x", nil); err == nil || len(fake.puts) != 0 {
		t.Fatalf("err = %v, puts = %d", err, len(fake.puts))
	}
}

// ── FromEnv ──────────────────────────────────────────────────────────────

func TestFromEnvLocalWithoutBucket(t *testing.T) {
	t.Setenv("S3_BUCKET", "")
	store, err := FromEnv(ctx)
	if _, ok := store.(*LocalStore); !ok || err != nil {
		t.Fatalf("store = %T, err = %v", store, err)
	}
}

func TestFromEnvS3WithBucket(t *testing.T) {
	t.Setenv("S3_BUCKET", "runs")
	t.Setenv("S3_ENDPOINT_URL", "http://minio:9000")
	t.Setenv("AWS_REGION", "us-east-1")
	store, err := FromEnv(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s3store, ok := store.(*S3Store)
	if !ok || s3store.Bucket != "runs" {
		t.Fatalf("store = %#v", store)
	}
	if opts := s3store.client.(*s3.Client).Options(); aws.ToString(opts.BaseEndpoint) != "http://minio:9000" || !opts.UsePathStyle {
		t.Fatalf("endpoint = %q, path style = %v", aws.ToString(opts.BaseEndpoint), opts.UsePathStyle)
	}
}
