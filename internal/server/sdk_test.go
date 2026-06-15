package server

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

func sdkClient(t *testing.T) *s3.Client {
	t.Helper()
	s, _ := testServer(t)
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return s3.New(s3.Options{
		BaseEndpoint: aws.String(ts.URL),
		Region:       "us-east-1",
		UsePathStyle: true,
		Credentials:  aws.AnonymousCredentials{},
	})
}

func TestSDKGetObject(t *testing.T) {
	client := sdkClient(t)

	out, err := client.GetObject(t.Context(), &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"),
		Key:    aws.String("hello.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer out.Body.Close()
	body, err := io.ReadAll(out.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "hello world\n" {
		t.Errorf("body = %q", body)
	}
	if out.ContentLength == nil || *out.ContentLength != 12 {
		t.Errorf("ContentLength = %v, want 12", out.ContentLength)
	}
	if out.LastModified == nil {
		t.Error("missing LastModified")
	}
}

func TestSDKHeadObject(t *testing.T) {
	client := sdkClient(t)

	out, err := client.HeadObject(t.Context(), &s3.HeadObjectInput{
		Bucket: aws.String("test-bucket"),
		Key:    aws.String("sub/nested.bin"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ContentLength == nil || *out.ContentLength != 3 {
		t.Errorf("ContentLength = %v, want 3", out.ContentLength)
	}
}

func TestSDKListBuckets(t *testing.T) {
	client := sdkClient(t)
	out, err := client.ListBuckets(t.Context(), &s3.ListBucketsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Buckets) != 1 || *out.Buckets[0].Name != "test-bucket" {
		t.Errorf("buckets = %+v, want test-bucket", out.Buckets)
	}
}

func TestSDKListObjectsV2Paginated(t *testing.T) {
	client := sdkClient(t)
	p := s3.NewListObjectsV2Paginator(client, &s3.ListObjectsV2Input{
		Bucket:  aws.String("test-bucket"),
		MaxKeys: aws.Int32(1),
	})
	var got []string
	for p.HasMorePages() {
		page, err := p.NextPage(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range page.Contents {
			got = append(got, *o.Key)
		}
	}
	want := []string{"hello.txt", "sub/nested.bin"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("keys = %v, want %v", got, want)
	}
}

func TestSDKListObjectsV1Delimiter(t *testing.T) {
	client := sdkClient(t)
	out, err := client.ListObjects(t.Context(), &s3.ListObjectsInput{
		Bucket:    aws.String("test-bucket"),
		Delimiter: aws.String("/"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Contents) != 1 || *out.Contents[0].Key != "hello.txt" {
		t.Errorf("contents = %+v, want hello.txt", out.Contents)
	}
	if len(out.CommonPrefixes) != 1 || *out.CommonPrefixes[0].Prefix != "sub/" {
		t.Errorf("prefixes = %+v, want sub/", out.CommonPrefixes)
	}
}

func TestSDKRangeGet(t *testing.T) {
	client := sdkClient(t)
	out, err := client.GetObject(t.Context(), &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"),
		Key:    aws.String("hello.txt"),
		Range:  aws.String("bytes=0-4"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer out.Body.Close()
	body, _ := io.ReadAll(out.Body)
	if string(body) != "hello" {
		t.Errorf("body = %q, want hello", body)
	}
	if out.ContentRange == nil || *out.ContentRange != "bytes 0-4/12" {
		t.Errorf("ContentRange = %v", out.ContentRange)
	}
}

func TestSDKHeadBucket(t *testing.T) {
	client := sdkClient(t)
	if _, err := client.HeadBucket(t.Context(), &s3.HeadBucketInput{
		Bucket: aws.String("test-bucket"),
	}); err != nil {
		t.Fatal(err)
	}
	_, err := client.HeadBucket(t.Context(), &s3.HeadBucketInput{
		Bucket: aws.String("absent-bucket"),
	})
	var notFound *types.NotFound
	if !errors.As(err, &notFound) {
		t.Errorf("HeadBucket error = %v, want NotFound", err)
	}
}

func TestSDKBucketLocationAndVersioning(t *testing.T) {
	client := sdkClient(t)

	loc, err := client.GetBucketLocation(t.Context(), &s3.GetBucketLocationInput{
		Bucket: aws.String("test-bucket"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if loc.LocationConstraint != "" {
		t.Errorf("LocationConstraint = %q, want empty (us-east-1)", loc.LocationConstraint)
	}

	ver, err := client.GetBucketVersioning(t.Context(), &s3.GetBucketVersioningInput{
		Bucket: aws.String("test-bucket"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if ver.Status != "" {
		t.Errorf("versioning Status = %q, want empty", ver.Status)
	}
}

func TestSDKPutDelete(t *testing.T) {
	client := sdkClient(t)
	ctx := t.Context()

	put, err := client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("test-bucket"),
		Key:    aws.String("written/by/sdk.txt"),
		Body:   strings.NewReader("sdk payload"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if put.ETag == nil || *put.ETag == "" {
		t.Error("PutObject response missing ETag")
	}
	out, err := client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"),
		Key:    aws.String("written/by/sdk.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(out.Body)
	out.Body.Close()
	if string(body) != "sdk payload" {
		t.Errorf("body = %q", body)
	}

	if _, err := client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String("test-bucket"),
		Key:    aws.String("written/by/sdk.txt"),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSDKConditionalPut(t *testing.T) {
	client := sdkClient(t)
	ctx := t.Context()
	put := func() error {
		_, err := client.PutObject(ctx, &s3.PutObjectInput{
			Bucket:      aws.String("test-bucket"),
			Key:         aws.String("state.tflock"),
			Body:        strings.NewReader("lock"),
			IfNoneMatch: aws.String("*"),
		})
		return err
	}
	if err := put(); err != nil {
		t.Fatal(err)
	}
	err := put()
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "PreconditionFailed" {
		t.Errorf("second conditional put error = %v, want PreconditionFailed", err)
	}
}

func TestSDKBucketLifecycle(t *testing.T) {
	client := sdkClient(t)
	ctx := t.Context()

	if _, err := client.CreateBucket(ctx, &s3.CreateBucketInput{
		Bucket: aws.String("sdk-bucket"),
	}); err != nil {
		t.Fatal(err)
	}
	_, err := client.CreateBucket(ctx, &s3.CreateBucketInput{
		Bucket: aws.String("sdk-bucket"),
	})
	var owned *types.BucketAlreadyOwnedByYou
	if !errors.As(err, &owned) {
		t.Errorf("re-create error = %v, want BucketAlreadyOwnedByYou", err)
	}
	if _, err := client.DeleteBucket(ctx, &s3.DeleteBucketInput{
		Bucket: aws.String("sdk-bucket"),
	}); err != nil {
		t.Fatal(err)
	}

	_, err = client.DeleteBucket(ctx, &s3.DeleteBucketInput{
		Bucket: aws.String("test-bucket"), // has objects
	})
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "BucketNotEmpty" {
		t.Errorf("delete non-empty error = %v, want BucketNotEmpty", err)
	}
}

func TestSDKMultipartUpload(t *testing.T) {
	client := sdkClient(t)
	ctx := t.Context()
	const part1 = "the first chunk of the multipart object "
	const part2 = "and the trailing chunk of the object"

	created, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String("test-bucket"),
		Key:    aws.String("large/blob.dat"),
	})
	if err != nil {
		t.Fatal(err)
	}

	var completed []types.CompletedPart
	for i, body := range []string{part1, part2} {
		n := int32(i + 1)
		up, err := client.UploadPart(ctx, &s3.UploadPartInput{
			Bucket:     aws.String("test-bucket"),
			Key:        aws.String("large/blob.dat"),
			UploadId:   created.UploadId,
			PartNumber: aws.Int32(n),
			Body:       strings.NewReader(body),
		})
		if err != nil {
			t.Fatalf("upload part %d: %v", n, err)
		}
		completed = append(completed, types.CompletedPart{ETag: up.ETag, PartNumber: aws.Int32(n)})
	}

	done, err := client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          aws.String("test-bucket"),
		Key:             aws.String("large/blob.dat"),
		UploadId:        created.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: completed},
	})
	if err != nil {
		t.Fatal(err)
	}
	if done.ETag == nil || !strings.HasSuffix(*done.ETag, `-2"`) {
		t.Errorf("complete ETag = %v, want -2 suffix", done.ETag)
	}

	out, err := client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"),
		Key:    aws.String("large/blob.dat"),
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(out.Body)
	out.Body.Close()
	if string(got) != part1+part2 {
		t.Errorf("multipart roundtrip mismatch: %q", got)
	}
}

func TestSDKMetadata(t *testing.T) {
	client := sdkClient(t)
	ctx := t.Context()
	if _, err := client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String("test-bucket"),
		Key:         aws.String("meta.json"),
		Body:        strings.NewReader("{}"),
		ContentType: aws.String("application/json"),
		Metadata:    map[string]string{"team": "platform", "env": "prod"},
	}); err != nil {
		t.Fatal(err)
	}
	out, err := client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String("test-bucket"),
		Key:    aws.String("meta.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ContentType == nil || *out.ContentType != "application/json" {
		t.Errorf("ContentType = %v", out.ContentType)
	}
	if out.Metadata["team"] != "platform" || out.Metadata["env"] != "prod" {
		t.Errorf("Metadata = %v", out.Metadata)
	}
}

func TestSDKCopyObject(t *testing.T) {
	client := sdkClient(t)
	ctx := t.Context()

	out, err := client.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:     aws.String("test-bucket"),
		Key:        aws.String("copied-by-sdk.txt"),
		CopySource: aws.String("test-bucket/hello.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.CopyObjectResult == nil || out.CopyObjectResult.LastModified == nil {
		t.Error("missing CopyObjectResult.LastModified")
	}
	got, err := client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"),
		Key:    aws.String("copied-by-sdk.txt"),
	})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(got.Body)
	got.Body.Close()
	if string(body) != "hello world\n" {
		t.Errorf("copied body = %q", body)
	}

	_, err = client.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:     aws.String("test-bucket"),
		Key:        aws.String("d.txt"),
		CopySource: aws.String("test-bucket/absent.txt"),
	})
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "NoSuchKey" {
		t.Errorf("copy missing source error = %v, want NoSuchKey", err)
	}
}

func TestSDKDeleteObjects(t *testing.T) {
	client := sdkClient(t)
	out, err := client.DeleteObjects(t.Context(), &s3.DeleteObjectsInput{
		Bucket: aws.String("test-bucket"),
		Delete: &types.Delete{
			Objects: []types.ObjectIdentifier{
				{Key: aws.String("hello.txt")},
				{Key: aws.String("not-there.txt")},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Deleted) != 2 || len(out.Errors) != 0 {
		t.Errorf("Deleted = %d, Errors = %v", len(out.Deleted), out.Errors)
	}
}

func TestSDKErrors(t *testing.T) {
	client := sdkClient(t)
	ctx := context.Background()

	_, err := client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String("test-bucket"),
		Key:    aws.String("no-such-key"),
	})
	var noKey *types.NoSuchKey
	if !errors.As(err, &noKey) {
		t.Errorf("GetObject error = %v, want NoSuchKey", err)
	}

	_, err = client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String("test-bucket"),
		Key:    aws.String("no-such-key"),
	})
	var notFound *types.NotFound
	if !errors.As(err, &notFound) {
		t.Errorf("HeadObject error = %v, want NotFound", err)
	}
}
