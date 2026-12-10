package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/glacier"
	"github.com/aws/aws-sdk-go-v2/service/glacier/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/mstgnz/cdn/pkg/circuitbreaker"
	cnf "github.com/mstgnz/cdn/pkg/config"
	"github.com/mstgnz/cdn/pkg/observability"
)

// https://docs.aws.amazon.com/amazonglacier/latest/dev/introduction.html
// https://docs.aws.amazon.com/sdk-for-go/v1/developer-guide/using-glacier-with-go-sdk.html
// https://docs.aws.amazon.com/cli/latest/reference/glacier/index.html

type AwsService interface {
	GlacierVaultList() *glacier.ListVaultsOutput
	GlacierUploadArchive(vaultName string, fileBuffer []byte) (*glacier.UploadArchiveOutput, error)
	GlacierInitiateRetrieval(vaultName, archiveId string, retrievalType string) (*glacier.InitiateJobOutput, error)
	GlacierListJobs(vaultName string) (*glacier.ListJobsOutput, error)
	GlacierGetJobOutput(vaultName, jobId string) (*glacier.GetJobOutputOutput, error)
	GlacierDescribeJob(vaultName, jobId string) (*glacier.DescribeJobOutput, error)
	GlacierInventoryRetrieval(vaultName string) (*glacier.InitiateJobOutput, error)
	GlacierDownloadToMinio(vaultName, jobId, targetBucket, targetPath string) error
	GlacierDownloadToLocal(vaultName, jobId, localPath string) error
	S3PutObject(ctx context.Context, bucketName string, objectName string, fileBuffer io.Reader) (*manager.UploadOutput, error)
	S3HeadObject(ctx context.Context, bucketName, objectName string) (*s3.HeadObjectOutput, error)
	S3HeadBucket(ctx context.Context, bucketName string) error
	S3ListObjects(ctx context.Context, bucketName, prefix string, fn func(key string, size int64) error) error
	S3GetObject(ctx context.Context, bucketName, objectName string) (*s3.GetObjectOutput, error)
	S3DeleteObject(ctx context.Context, bucketName, objectName string) error
	ListBuckets(ctx context.Context) ([]s3types.Bucket, error)
	BucketExists(bucketName string) bool
	IsConnected() bool
}

// awsResponseHeaderTimeout bounds the wait for response headers after a request,
// body included, has been fully written. Large uploads and downloads are not
// capped by it; it stops a stalled endpoint from holding an upload or a read open.
const awsResponseHeaderTimeout = 30 * time.Second

type awsService struct {
	cfg aws.Config
	cb  *circuitbreaker.CircuitBreaker

	// s3 is shared by every call. SDK clients are safe for concurrent use, and one
	// client means one transport, so connections are reused instead of each call
	// paying a new TLS handshake.
	s3 *s3.Client
}

func NewAwsService() AwsService {
	// The SDK's default transport waits for response headers forever, and the
	// upload mirror and the read fallback run without a deadline of their own.
	httpClient := awshttp.NewBuildableClient().WithTransportOptions(func(tr *http.Transport) {
		tr.ResponseHeaderTimeout = awsResponseHeaderTimeout
	})

	cfg, err := config.LoadDefaultConfig(context.TODO(),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			cnf.GetEnvOrDefault("AWS_ACCESS_KEY_ID", ""), cnf.GetEnvOrDefault("AWS_SECRET_ACCESS_KEY", ""), "")),
		config.WithHTTPClient(httpClient),
	)
	if err != nil {
		// The archive stays on: every call fails and says so, and a DELETE answers
		// 500 rather than leave an archived copy that GET would serve again later.
		logger := observability.Logger()
		logger.Error().Err(err).Msg("AWS config did not load; every AWS call, archive deletes included, fails until it is fixed")
	}

	cb := circuitbreaker.NewCircuitBreaker(
		"aws-service",
		5,              // 5 failures to open
		3,              // 3 successes to close
		10*time.Second, // 10 second timeout
		100,            // max 100 concurrent requests
	)

	return &awsService{
		cfg: cfg,
		cb:  cb,
		s3:  s3.NewFromConfig(cfg),
	}
}

// S3PutObject stores an object in the archive tier.
//
// The storage class is Glacier *Instant* Retrieval, not the plain Glacier class
// this used to use. Both cost about the same to store, but plain Glacier
// (Flexible Retrieval) cannot be read with a GET at all: it needs a RestoreObject
// call and then minutes to hours before a temporary copy becomes readable. That
// is unusable behind a CDN URL, where the whole point is that an object aged out
// of MinIO is still served on request. Instant Retrieval answers a normal GET in
// milliseconds, which is what makes ServeArchived possible.
//
// Two AWS billing rules are worth knowing before tuning this: objects under
// 128 KB are billed as 128 KB, and deleting before 90 days is billed as 90 days.
func (as *awsService) S3PutObject(ctx context.Context, bucketName string, objectName string, fileBuffer io.Reader) (*manager.UploadOutput, error) {
	uploader := manager.NewUploader(as.s3)
	return uploader.Upload(ctx, &s3.PutObjectInput{
		Bucket:       aws.String(bucketName),
		Key:          aws.String(objectName),
		Body:         fileBuffer,
		StorageClass: s3types.StorageClassGlacierIr,
	})
}

// S3HeadObject reports an object's metadata without transferring its body. This
// is what makes deleting from MinIO safe: the retention job proves the archived
// copy is there, and how large it is, before removing the local one.
func (as *awsService) S3HeadObject(ctx context.Context, bucketName, objectName string) (*s3.HeadObjectOutput, error) {
	return as.s3.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(bucketName),
		Key:    aws.String(objectName),
	})
}

// S3HeadBucket reports whether the bucket exists and this account can reach it.
//
// Deliberately not ListBuckets-and-compare, which is what BucketExists does: that
// needs s3:ListAllMyBuckets across the whole account, a permission a properly
// scoped archive credential has no reason to hold. HeadBucket only needs access
// to the one bucket being asked about.
func (as *awsService) S3HeadBucket(ctx context.Context, bucketName string) error {
	_, err := as.s3.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(bucketName)})
	return err
}

// S3ListObjects walks a prefix, calling fn once per object.
//
// Callback rather than a returned slice because an archive bucket can hold tens
// of millions of keys: materialising that would cost gigabytes and delay the
// first result until the last page had been fetched. Returning an error from fn
// stops the walk and surfaces here.
func (as *awsService) S3ListObjects(ctx context.Context, bucketName, prefix string, fn func(key string, size int64) error) error {
	paginator := s3.NewListObjectsV2Paginator(as.s3, &s3.ListObjectsV2Input{
		Bucket: aws.String(bucketName),
		Prefix: aws.String(prefix),
	})

	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return err
		}
		for _, obj := range page.Contents {
			if obj.Key == nil {
				continue
			}
			var size int64
			if obj.Size != nil {
				size = *obj.Size
			}
			if err := fn(*obj.Key, size); err != nil {
				return err
			}
		}
	}
	return nil
}

// S3GetObject opens an archived object for reading. The caller owns the returned
// Body and must close it. Glacier Instant Retrieval serves this like any other
// S3 class, so there is no restore step and no job to poll.
func (as *awsService) S3GetObject(ctx context.Context, bucketName, objectName string) (*s3.GetObjectOutput, error) {
	return as.s3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucketName),
		Key:    aws.String(objectName),
	})
}

// S3DeleteObject removes one object. S3 answers a key it does not hold with
// success too, so deleting twice, or deleting something never archived, is not
// an error.
func (as *awsService) S3DeleteObject(ctx context.Context, bucketName, objectName string) error {
	_, err := as.s3.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(bucketName),
		Key:    aws.String(objectName),
	})
	return err
}

func (as *awsService) ListBuckets(ctx context.Context) ([]s3types.Bucket, error) {
	result, err := as.s3.ListBuckets(ctx, &s3.ListBucketsInput{})
	var buckets []s3types.Bucket
	if err == nil {
		buckets = result.Buckets
	}
	return buckets, err
}

func (as *awsService) BucketExists(bucketName string) bool {
	buckets, _ := as.ListBuckets(context.Background())
	for _, v := range buckets {
		if *v.Name == bucketName {
			return true
		}
	}
	return false
}

func (as *awsService) GlacierVaultList() *glacier.ListVaultsOutput {
	glacierCls := glacier.NewFromConfig(as.cfg)
	result, _ := glacierCls.ListVaults(context.Background(), &glacier.ListVaultsInput{})

	/*for _, vault := range result.VaultList {
		fmt.Println(*vault.VaultName)
	}*/

	return result
}

func (as *awsService) GlacierUploadArchive(vaultName string, fileBuffer []byte) (*glacier.UploadArchiveOutput, error) {
	glacierCls := glacier.NewFromConfig(as.cfg)
	return glacierCls.UploadArchive(context.Background(), &glacier.UploadArchiveInput{
		VaultName: &vaultName,
		Body:      bytes.NewReader(fileBuffer),
	})
}

func (as *awsService) IsConnected() bool {
	ctx, cancel := context.WithTimeout(context.Background(), awsResponseHeaderTimeout)
	defer cancel()
	_, err := as.ListBuckets(ctx)
	return err == nil
}

func (as *awsService) GlacierInitiateRetrieval(vaultName, archiveId string, retrievalType string) (*glacier.InitiateJobOutput, error) {
	glacierCls := glacier.NewFromConfig(as.cfg)

	// Default to standard retrieval if not specified
	if retrievalType == "" {
		retrievalType = "Standard"
	}

	jobParams := &glacier.InitiateJobInput{
		VaultName: &vaultName,
		JobParameters: &types.JobParameters{
			Type:        aws.String("archive-retrieval"),
			ArchiveId:   &archiveId,
			Tier:        &retrievalType, // Standard, Bulk, or Expedited
			Description: aws.String(fmt.Sprintf("Archive retrieval for %s", archiveId)),
		},
	}

	return glacierCls.InitiateJob(context.Background(), jobParams)
}

func (as *awsService) GlacierListJobs(vaultName string) (*glacier.ListJobsOutput, error) {
	glacierCls := glacier.NewFromConfig(as.cfg)
	return glacierCls.ListJobs(context.Background(), &glacier.ListJobsInput{
		VaultName: &vaultName,
	})
}

func (as *awsService) GlacierGetJobOutput(vaultName, jobId string) (*glacier.GetJobOutputOutput, error) {
	glacierCls := glacier.NewFromConfig(as.cfg)
	return glacierCls.GetJobOutput(context.Background(), &glacier.GetJobOutputInput{
		VaultName: &vaultName,
		JobId:     &jobId,
	})
}

func (as *awsService) GlacierDescribeJob(vaultName, jobId string) (*glacier.DescribeJobOutput, error) {
	glacierCls := glacier.NewFromConfig(as.cfg)
	return glacierCls.DescribeJob(context.Background(), &glacier.DescribeJobInput{
		VaultName: &vaultName,
		JobId:     &jobId,
	})
}

func (as *awsService) GlacierInventoryRetrieval(vaultName string) (*glacier.InitiateJobOutput, error) {
	glacierCls := glacier.NewFromConfig(as.cfg)

	jobParams := &glacier.InitiateJobInput{
		VaultName: &vaultName,
		JobParameters: &types.JobParameters{
			Type:        aws.String("inventory-retrieval"),
			Description: aws.String(fmt.Sprintf("Inventory retrieval for vault %s", vaultName)),
			Format:      aws.String("JSON"),
		},
	}

	return glacierCls.InitiateJob(context.Background(), jobParams)
}

// GlacierDownloadToMinio downloads a completed Glacier job directly to MinIO
func (as *awsService) GlacierDownloadToMinio(vaultName, jobId, targetBucket, targetPath string) error {
	glacierCls := glacier.NewFromConfig(as.cfg)

	// Get the archive data
	result, err := glacierCls.GetJobOutput(context.Background(), &glacier.GetJobOutputInput{
		VaultName: &vaultName,
		JobId:     &jobId,
	})
	if err != nil {
		return fmt.Errorf("failed to get job output: %w", err)
	}
	defer result.Body.Close()

	// Upload to MinIO via S3 API
	uploader := manager.NewUploader(as.s3)

	_, err = uploader.Upload(context.Background(), &s3.PutObjectInput{
		Bucket: aws.String(targetBucket),
		Key:    aws.String(targetPath),
		Body:   result.Body,
	})

	return err
}

// GlacierDownloadToLocal downloads a completed Glacier job to local file system
func (as *awsService) GlacierDownloadToLocal(vaultName, jobId, localPath string) error {
	glacierCls := glacier.NewFromConfig(as.cfg)

	// Get the archive data
	result, err := glacierCls.GetJobOutput(context.Background(), &glacier.GetJobOutputInput{
		VaultName: &vaultName,
		JobId:     &jobId,
	})
	if err != nil {
		return fmt.Errorf("failed to get job output: %w", err)
	}
	defer result.Body.Close()

	// Create local file
	file, err := os.Create(localPath)
	if err != nil {
		return fmt.Errorf("failed to create local file: %w", err)
	}
	defer file.Close()

	// Copy data to local file
	_, err = io.Copy(file, result.Body)
	if err != nil {
		return fmt.Errorf("failed to write to local file: %w", err)
	}

	return nil
}
