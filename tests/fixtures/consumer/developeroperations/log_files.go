package developeroperations

import (
	"context"

	"github.com/weiloon1234/Foundry-Go/logging"
)

// doc-example:begin log-file-controls
func TailLog(ctx context.Context, owner *logging.Sink, id logging.FileID) (logging.FileChunk, error) {
	return owner.ReadFile(ctx, logging.FileRead{ID: id, Offset: -1, Limit: 65536})
}

func RotateLog(ctx context.Context, owner *logging.Sink, id logging.FileID) error {
	return owner.RotateFile(ctx, id)
}

func ClearLog(ctx context.Context, owner *logging.Sink, id logging.FileID) error {
	return owner.ClearFile(ctx, id)
}

func DeleteLogArchive(ctx context.Context, owner *logging.Sink, id logging.FileID) error {
	return owner.DeleteArchive(ctx, id)
}

// doc-example:end log-file-controls

// doc-example:begin other-process-log
// TailProcessLog reads the end of the file that another process writes, such as
// /var/log/shop/default-worker.jsonl. The chunk is empty before its first start.
func TailProcessLog(ctx context.Context, path string) (logging.FileChunk, error) {
	reader, err := logging.OpenFileReader(path)
	if err != nil {
		return logging.FileChunk{}, err
	}
	defer reader.Close()
	files, err := reader.Files(ctx)
	if err != nil || len(files) == 0 {
		return logging.FileChunk{}, err
	}
	return reader.ReadFile(ctx, logging.FileRead{ID: files[0].ID, Offset: -1, Limit: 65536})
}

// doc-example:end other-process-log
