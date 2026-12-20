package ultron

import (
	"context"
	"errors"
)

func grpcDialer(addr string) func(ctx context.Context) (workerConn, error) {
	return func(context.Context) (workerConn, error) { return nil, errors.New("ultron: gRPC not implemented yet") }
}
