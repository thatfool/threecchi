package main

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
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
