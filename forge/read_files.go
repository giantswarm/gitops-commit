package forge

import (
	"context"
	"encoding/hex"
	"fmt"

	"golang.org/x/sync/errgroup"
)

// ReadFilesAt reads paths at a full commit SHA with at most parallelism reads
// in flight. Results follow paths in input order. The first read to fail
// cancels the remaining reads and returns an error wrapping the cause and
// naming the path, with no partial results.
func ReadFilesAt(ctx context.Context, reader Reader, repo Repository, sha string, paths []string, parallelism int) ([][]byte, error) {
	if decoded, err := hex.DecodeString(sha); err != nil || len(decoded) != 20 {
		return nil, fmt.Errorf("read files at %q: expected a full commit SHA", sha)
	}
	if parallelism < 1 {
		return nil, fmt.Errorf("read files: parallelism must be positive, got %d", parallelism)
	}
	contents := make([][]byte, len(paths))
	reads, readContext := errgroup.WithContext(ctx)
	reads.SetLimit(min(parallelism, len(paths)))
	for index, path := range paths {
		if readContext.Err() != nil {
			break
		}
		reads.Go(func() error {
			if readContext.Err() != nil {
				return nil
			}
			content, err := reader.ReadFile(readContext, repo, sha, path)
			if err != nil {
				return fmt.Errorf("read %s at %s in %s: %w", path, sha, repo, err)
			}
			contents[index] = content
			return nil
		})
	}
	if err := reads.Wait(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return contents, nil
}
