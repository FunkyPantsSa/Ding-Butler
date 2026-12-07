// Package ptzcontrol serializes commands from HTTP and gRPC for each camera.
package ptzcontrol

import (
	"context"
	"sync"

	"github.com/ding-butler/mi-butler/media/internal/miaccount"
)

type deviceQueue struct {
	slot chan struct{}
	refs int
}

var queues = struct {
	sync.Mutex
	devices map[string]*deviceQueue
}{devices: make(map[string]*deviceQueue)}

func Device(source, streamID string) string {
	if did, ok := miaccount.PresetDevice(source); ok {
		return "xiaomi:" + did
	}
	return "stream:" + streamID
}

func Lock(ctx context.Context, device string) (func(), error) {
	queues.Lock()
	queue := queues.devices[device]
	if queue == nil {
		queue = &deviceQueue{slot: make(chan struct{}, 1)}
		queues.devices[device] = queue
	}
	queue.refs++
	queues.Unlock()
	release := func() {
		queues.Lock()
		defer queues.Unlock()
		queue.refs--
		if queue.refs == 0 {
			delete(queues.devices, device)
		}
	}
	select {
	case queue.slot <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-queue.slot
			release()
			return nil, err
		}
		return func() {
			<-queue.slot
			release()
		}, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}
