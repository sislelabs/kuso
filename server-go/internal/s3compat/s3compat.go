// Package s3compat holds the S3 client settings every S3-compatible store
// kuso is used with accepts: AWS, MinIO, Backblaze B2, Hetzner.
package s3compat

import (
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// Checksums keeps the SDK's x-amz-checksum headers, on by default since
// early 2025, off every request: Hetzner and B2 refuse them.
func Checksums(o *s3.Options) {
	o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	o.APIOptions = append(o.APIOptions, contentMD5OnDelete)
}

// contentMD5OnDelete: DeleteObjects has to carry a checksum, so the setting
// above doesn't reach it. Content-MD5 is the form every store takes.
func contentMD5OnDelete(stack *middleware.Stack) error {
	if stack.ID() != "DeleteObjects" {
		return nil
	}
	_, _ = stack.Initialize.Remove("AWSChecksum:SetupInputContext")
	_, _ = stack.Build.Remove("AWSChecksum:RequestMetricsTracking")
	_, _ = stack.Finalize.Remove("AWSChecksum:ComputeInputPayloadChecksum")
	_, _ = stack.Finalize.Remove("addInputChecksumTrailer")
	return smithyhttp.AddContentChecksumMiddleware(stack)
}
