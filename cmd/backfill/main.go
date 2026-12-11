// Command backfill copies existing objects from local storage into the archive.
//
// It exists because archiving only applies to uploads made after it was turned
// on. Everything already sitting in MinIO has no archived copy, and until it
// does, retention and the /archive endpoint will both (correctly) refuse to free
// any of it. This is the one-time job that closes that gap, and the weekly
// catch-up for uploads the mirror queue lost (`-since` a week ago).
//
// # It copies, it never moves
//
// There is no delete call anywhere in this program. Local copies are left
// exactly as they were. Freeing space is a separate, deliberate act performed
// later by the retention job or the /archive endpoint, both of which re-verify
// before removing anything.
//
// # It stops cleanly and resumes
//
// The first SIGINT or SIGTERM stops feeding new objects and lets the running
// transfers finish; a second one aborts them. Progress lines and the final
// report print a resume point: every key at or before it is archived, so
// `-resume` with that value continues without re-checking any of them. A failed
// object holds the resume point before it, and a bucket whose archive
// destination is unreachable holds it at that bucket's start, so the next run
// retries them. Either way the run exits non-zero and never reports Complete.
//
// Without `-resume` a rerun is still safe, just slower: each object is checked
// against the archive first, at the cost of one HeadObject per object.
//
// # Usage
//
//	backfill                                  # report what would be uploaded, change nothing
//	backfill -apply                           # do it
//	backfill -apply -before 2026-01-01        # only objects modified before that UTC day
//	backfill -apply -since 2026-01-01 -before 2026-07-01
//	backfill -apply -resume 'photos/2024/05/x.pdf' -before 2026-01-01
//	timeout -s INT 11h backfill -apply ...    # a night's run that stops itself cleanly
//	backfill -apply -buckets photos           # limit to one bucket
//	backfill -apply -workers 16               # more concurrency
//
// A resumed run must use the same -buckets, -since and -before as the run that
// printed the resume point.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"github.com/minio/minio-go/v7"

	"github.com/mstgnz/cdn/pkg/config"
	"github.com/mstgnz/cdn/service"
)

type stats struct {
	scanned     atomic.Int64
	outside     atomic.Int64
	uploaded    atomic.Int64
	skipped     atomic.Int64
	gone        atomic.Int64
	vanished    atomic.Int64 // uploaded, then found gone from MinIO
	left        atomic.Int64 // queued when the stop signal came, never started
	failed      atomic.Int64
	unreachable atomic.Int64 // buckets, not objects
	bytes       atomic.Int64
}

func main() {
	var (
		apply     = flag.Bool("apply", false, "actually upload; without this the run only reports what it would do")
		bucketArg = flag.String("buckets", "", "comma-separated buckets to process (default: all)")
		workers   = flag.Int("workers", 8, "concurrent object transfers")
		limit     = flag.Int64("limit", 0, "stop after this many objects (0 = no limit), for trial runs")
		every     = flag.Duration("progress", 10*time.Second, "how often to print progress")
		sinceArg  = flag.String("since", "", "only objects modified on or after this UTC day (YYYY-MM-DD)")
		beforeArg = flag.String("before", "", "only objects modified before this UTC day (YYYY-MM-DD)")
		resumeArg = flag.String("resume", "", "continue after <bucket>/<key>, as printed by an earlier run")
	)
	flag.Parse()

	if err := godotenv.Load(".env"); err != nil {
		fmt.Fprintln(os.Stderr, "note: .env not loaded, relying on the process environment")
	}

	if *workers < 1 {
		*workers = 1
	}

	dates, err := newWindow(*sinceArg, *beforeArg)
	if err != nil {
		fatal(err.Error())
	}

	aws := service.NewAwsService()
	archive := service.NewArchive(aws)
	if !archive.Enabled() {
		fatal("archive is not configured; set AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and AWS_REGION (and leave ARCHIVE_ENABLED unset or true)")
	}

	minioClient := service.MinioClient()
	store := service.MinioStore{Client: minioClient}
	tiering := service.NewTiering(store, archive)

	// The first signal stops feeding and lets running transfers finish, so the
	// resume point is exact. A second one aborts them; nothing needs unwinding,
	// a partly populated archive is what a rerun continues from.
	stop := make(chan struct{})
	ctx, abort := context.WithCancel(context.Background())
	defer abort()
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-signals
		fmt.Fprintln(os.Stderr, "\nstopping: no new objects, waiting for running transfers (signal again to abort them)")
		close(stop)
		<-signals
		fmt.Fprintln(os.Stderr, "aborting running transfers")
		abort()
	}()

	buckets, err := targetBuckets(ctx, store, *bucketArg)
	if err != nil {
		fatal("listing buckets: " + err.Error())
	}

	mode := "DRY RUN (nothing will be uploaded; pass -apply to run for real)"
	if *apply {
		mode = "APPLYING"
	}
	fmt.Printf("%s\nbuckets: %s\nobjects: %s\nworkers: %d\n\n", mode, strings.Join(buckets, ", "), dates, *workers)

	// Check every destination before transferring anything. Nothing creates an
	// archive bucket for you, and without this check a missing one is discovered
	// one failed upload at a time: with tens of millions of objects that is tens
	// of millions of identical errors and a run that has to be started over.
	inScope, unreachable := checkDestinations(ctx, archive, buckets)
	if len(unreachable) > 0 {
		reportUnreachable(unreachable)
	}
	if len(inScope) == len(unreachable) {
		fatal("no bucket has a reachable archive destination")
	}

	startAfter := ""
	if *resumeArg != "" {
		bucket, key, err := parseResume(*resumeArg)
		if err != nil {
			fatal(err.Error())
		}
		at := indexOf(inScope, bucket)
		if at < 0 {
			fatal(fmt.Sprintf("-resume names bucket %q, which is not in this run (%s); use the same -buckets as the run that printed it", bucket, strings.Join(inScope, ", ")))
		}
		inScope, startAfter = inScope[at:], key
		fmt.Printf("resuming in %s after %q\n\n", bucket, key)
	}

	var s stats
	var resume resumeState
	start := time.Now()
	done := make(chan struct{})
	go progress(&s, &resume, start, *every, *apply, done)

	b := &runner{
		tiering: tiering, store: store, archive: archive, dates: dates, stats: &s,
		apply: *apply, workers: *workers, limit: *limit, stop: stop,
	}
	for i, bucket := range inScope {
		if stopped(stop) || ctx.Err() != nil {
			break
		}
		after := ""
		if i == 0 {
			after = startAfter
		}
		mark := newProgressMark(after)
		resume.begin(bucket, mark)
		if _, down := unreachable[bucket]; down {
			// Nothing in it was looked at, so the resume point stops here.
			s.unreachable.Add(1)
			resume.end(false)
			continue
		}
		resume.end(b.run(ctx, bucket, after, mark))
	}
	if !stopped(stop) && ctx.Err() == nil {
		resume.finishAll()
	}

	close(done)
	report(&s, &resume, start, *apply, stopped(stop) || ctx.Err() != nil)
}

func stopped(stop <-chan struct{}) bool {
	select {
	case <-stop:
		return true
	default:
		return false
	}
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

// checkDestinations keeps the in-scope buckets in order and names those whose
// archive destination cannot be reached, so one misconfigured bucket does not
// stop the rest. An unreachable bucket stays in the list: it holds the resume
// point and keeps the run from reporting itself complete.
func checkDestinations(ctx context.Context, archive service.Archive, buckets []string) (inScope []string, unreachable map[string]error) {
	unreachable = map[string]error{}
	for _, b := range buckets {
		// Out of scope is a deliberate configuration, not a problem to report
		// alongside genuinely broken destinations.
		if !archive.InScope(b) {
			fmt.Printf("skipping %s: not in the archive scope (ARCHIVE_ONLY_BUCKETS)\n", b)
			continue
		}
		inScope = append(inScope, b)
		if err := archive.Reachable(ctx, b); err != nil {
			unreachable[b] = err
		}
	}
	return inScope, unreachable
}

// reportUnreachable explains what to do about it, in the terms of whichever
// layout is configured.
func reportUnreachable(unreachable map[string]error) {
	fmt.Fprintln(os.Stderr, "\nThese buckets have no reachable archive destination and will be skipped:")
	for b, err := range unreachable {
		fmt.Fprintf(os.Stderr, "  %-24s %v\n", b, err)
	}

	region := config.GetEnvOrDefault("AWS_REGION", "$AWS_REGION")
	if target := strings.TrimSpace(config.GetEnvOrDefault("ARCHIVE_BUCKET", "")); target != "" {
		fmt.Fprintf(os.Stderr, "\nARCHIVE_BUCKET is %q. Create it once:\n", target)
		fmt.Fprint(os.Stderr, createBucketHelp(target, region))
		return
	}

	fmt.Fprint(os.Stderr, `
ARCHIVE_BUCKET is unset, so each bucket above needs an S3 bucket of the same
name. S3 bucket names are unique across every AWS account, so ordinary names are
usually already taken by someone else, and no amount of retrying will free them.

The way out is to set ARCHIVE_BUCKET to a single name you can register, which
holds every bucket under a "<minio-bucket>/" prefix. Decide before transferring
anything: the mapping is resolved fresh on every read, so changing it later
strands whatever was already archived. See docs/guides/archive.md.
`)
}

func createBucketHelp(bucket, region string) string {
	return fmt.Sprintf(`  aws s3api create-bucket --bucket %s --region %s \
      --create-bucket-configuration LocationConstraint=%s
  aws s3api put-public-access-block --bucket %s \
      --public-access-block-configuration BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true

The bucket is not created automatically: region, public access blocking,
encryption and versioning are decisions that belong to whoever owns the AWS
account, and a bucket of user uploads created with defaults is worse than a
clear error.
`, bucket, region, region, bucket)
}

func targetBuckets(ctx context.Context, store service.ObjectStore, arg string) ([]string, error) {
	if strings.TrimSpace(arg) != "" {
		var out []string
		for _, b := range strings.Split(arg, ",") {
			if b = strings.TrimSpace(b); b != "" {
				out = append(out, b)
			}
		}
		return out, nil
	}

	infos, err := store.ListBuckets(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(infos))
	for _, b := range infos {
		out = append(out, b.Name)
	}
	return out, nil
}

type queued struct {
	seq int64
	obj minio.ObjectInfo
}

// runner holds what every bucket of one run shares.
type runner struct {
	tiering *service.Tiering
	store   service.ObjectStore
	archive service.Archive
	dates   window
	stats   *stats
	apply   bool
	workers int
	limit   int64
	stop    <-chan struct{}
}

// run walks one bucket, feeding objects to a fixed pool of workers, and reports
// whether the whole bucket was covered without a failure.
//
// The listing is streamed rather than collected: a bucket here can hold tens of
// millions of objects, and materialising that as a slice before starting work
// would cost gigabytes and delay the first upload by however long the full walk
// takes.
func (b *runner) run(ctx context.Context, bucket, startAfter string, mark *progressMark) bool {
	s := b.stats
	listCtx, endListing := context.WithCancel(ctx)
	defer endListing()
	objects := b.store.ListObjects(listCtx, bucket, minio.ListObjectsOptions{Recursive: true, StartAfter: startAfter})

	var wg sync.WaitGroup
	queue := make(chan queued, b.workers*4)

	for i := 0; i < b.workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for q := range queue {
				if stopped(b.stop) {
					// Not started: the resume point stays before it, so the next
					// run copies it.
					s.left.Add(1)
					mark.finish(q.seq, false)
					continue
				}
				mark.finish(q.seq, b.handle(ctx, bucket, q.obj))
			}
		}()
	}

	complete := true
	for obj := range objects {
		if stopped(b.stop) || ctx.Err() != nil {
			complete = false
			break
		}
		if obj.Err != nil {
			s.failed.Add(1)
			fmt.Fprintf(os.Stderr, "FAILED listing %s: %v\n", bucket, obj.Err)
			mark.stall()
			continue
		}
		if !b.dates.contains(obj.LastModified) {
			s.outside.Add(1)
			continue
		}
		if b.limit > 0 && s.scanned.Load() >= b.limit {
			complete = false
			break
		}
		s.scanned.Add(1)
		queue <- queued{seq: mark.feed(obj.Key), obj: obj}
	}

	close(queue)
	wg.Wait()

	// After an early stop the lister still sends its cancellation error before
	// closing the channel; reading it lets that goroutine end.
	endListing()
	for range objects {
	}
	return complete && !mark.stalled() && ctx.Err() == nil
}

// handle archives one object and reports whether it is now safe to resume past.
func (b *runner) handle(ctx context.Context, bucket string, obj minio.ObjectInfo) bool {
	s := b.stats
	if !b.apply {
		// Ask the archive whether it already holds this object, but stop there.
		// That is one HeadObject per object and no transfer.
		ok, _, err := b.tiering.VerifyArchived(ctx, bucket, obj.Key, obj.Size)
		switch {
		case err != nil:
			s.failed.Add(1)
			return false
		case ok:
			s.skipped.Add(1)
		default:
			s.uploaded.Add(1)
			s.bytes.Add(obj.Size)
		}
		return true
	}

	// evict=false is the whole point: this copies, it never moves.
	res := b.tiering.ArchiveKnownObject(ctx, bucket, obj.Key, obj.Size, false)
	if res.Outcome == service.TierArchivedKept {
		if !res.Copied {
			s.skipped.Add(1)
			return true
		}
		s.uploaded.Add(1)
		s.bytes.Add(obj.Size)

		// Gone from MinIO during the copy: a DELETE whose archive remove ran
		// before this copy landed, or an eviction. Never undone here (an evicted
		// object's archived copy is its only one); named for the operator.
		if _, err := b.store.StatObject(ctx, bucket, obj.Key, minio.StatObjectOptions{}); service.IsNoSuchKey(err) {
			s.vanished.Add(1)
			fmt.Fprintf(os.Stderr, "NOTE %s/%s left MinIO during its copy; if it was deleted, remove %s by hand\n",
				bucket, obj.Key, b.archive.Location(bucket, obj.Key))
		}
		return true
	}

	// Deleted since it was listed: nothing is left to copy, and nothing to retry.
	if _, err := b.store.StatObject(ctx, bucket, obj.Key, minio.StatObjectOptions{}); service.IsNoSuchKey(err) {
		s.gone.Add(1)
		return true
	}
	s.failed.Add(1)
	fmt.Fprintf(os.Stderr, "FAILED %s/%s: %v\n", bucket, obj.Key, res.Err)
	return false
}

// resumeLabel names the resume point by mode. A dry run passes objects it did
// not upload, so its point must never be handed to -apply.
func resumeLabel(apply bool) string {
	if apply {
		return "resume"
	}
	return "dry-run-resume"
}

func progress(s *stats, resume *resumeState, start time.Time, every time.Duration, apply bool, done <-chan struct{}) {
	if every <= 0 {
		return
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()

	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			elapsed := time.Since(start).Seconds()
			scanned := s.scanned.Load()
			fmt.Printf("[%s] scanned=%d uploaded=%d skipped=%d gone=%d failed=%d outside=%d %.1f GiB  %.0f obj/s  %s=%s\n",
				time.Since(start).Truncate(time.Second),
				scanned, s.uploaded.Load(), s.skipped.Load(), s.gone.Load(), s.failed.Load(), s.outside.Load(),
				float64(s.bytes.Load())/(1<<30),
				float64(scanned)/elapsed,
				resumeLabel(apply), shellQuote(resume.token()))
		}
	}
}

func report(s *stats, resume *resumeState, start time.Time, apply, interrupted bool) {
	verb := "would upload"
	if apply {
		verb = "uploaded"
	}

	fmt.Printf("\n%s\n", strings.Repeat("-", 60))
	if interrupted {
		fmt.Println("interrupted")
	}
	fmt.Printf("elapsed  : %s\n", time.Since(start).Truncate(time.Second))
	fmt.Printf("scanned  : %d\n", s.scanned.Load())
	fmt.Printf("outside  : %d (not in the date range)\n", s.outside.Load())
	fmt.Printf("%-9s: %d (%.2f GiB)\n", verb, s.uploaded.Load(), float64(s.bytes.Load())/(1<<30))
	fmt.Printf("skipped  : %d (already archived)\n", s.skipped.Load())
	fmt.Printf("gone     : %d (deleted after listing)\n", s.gone.Load())
	fmt.Printf("failed   : %d\n", s.failed.Load())
	if n := s.left.Load(); n > 0 {
		fmt.Printf("left     : %d (queued when stopped; the next run copies them)\n", n)
	}
	if n := s.vanished.Load(); n > 0 {
		fmt.Printf("vanished : %d (left MinIO during the copy; see the NOTE lines)\n", n)
	}
	if n := s.unreachable.Load(); n > 0 {
		fmt.Printf("buckets  : %d not processed, archive destination unreachable\n", n)
	}

	switch token := resume.token(); {
	case token != "" && apply:
		fmt.Printf("\nNot complete. Continue with the same flags plus:\n  -resume %s\n", shellQuote(token))
	case token != "":
		fmt.Printf("\nDry run not complete. Continue the dry run (never an -apply run: nothing was uploaded) with:\n  -resume %s\n", shellQuote(token))
	default:
		fmt.Println("\nComplete: every object in range was covered.")
	}

	if !apply && s.uploaded.Load() > 0 {
		fmt.Printf("\nRerun with -apply to transfer them. Nothing is ever deleted locally;\nfreeing space is done afterwards by the retention job or POST /archive.\n")
	}
	if s.failed.Load() > 0 || s.unreachable.Load() > 0 {
		os.Exit(1)
	}
}

func fatal(msg string) {
	fmt.Fprintln(os.Stderr, "backfill: "+msg)
	os.Exit(1)
}
