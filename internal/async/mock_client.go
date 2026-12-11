package async

import (
	"context"

	"github.com/hibiken/asynq"
)

// MockClient implements the AsyncClient interface for testing
type MockClient struct {
	EnqueueCallCount int
	LastTask         *asynq.Task
	LastOpts         []asynq.Option
	Error            error
}

func (m *MockClient) Close() error {
	return nil
}

func (m *MockClient) EnqueueContext(_ context.Context, task *asynq.Task, opt ...asynq.Option) (*asynq.TaskInfo, error) {
	return m.enqueue(task, opt)
}

func (m *MockClient) Ping() error {
	return nil
}

func (m *MockClient) enqueue(task *asynq.Task, opts []asynq.Option) (*asynq.TaskInfo, error) {
	m.EnqueueCallCount++

	m.LastTask = task
	m.LastOpts = opts
	if m.Error != nil {
		return nil, m.Error
	}

	return &asynq.TaskInfo{ID: "mock-task-id"}, nil
}
