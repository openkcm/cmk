package tasks

import (
	"context"
	"log/slog"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	"github.com/openkcm/cmk/internal/async"
	"github.com/openkcm/cmk/internal/config"
	"github.com/openkcm/cmk/internal/constants"
	"github.com/openkcm/cmk/internal/errs"
	"github.com/openkcm/cmk/internal/log"
	"github.com/openkcm/cmk/internal/model"
	"github.com/openkcm/cmk/internal/repo"
	asyncUtils "github.com/openkcm/cmk/utils/async"
)

type WorkflowUpdater interface {
	AutoAssignApprovers(ctx context.Context, workflowID uuid.UUID) (*model.Workflow, error)
	HandleTerminalWorkflow(ctx context.Context, workflow *model.Workflow) error
}

type WorkflowProcessor struct {
	updater WorkflowUpdater
	repo    repo.Repo
}

func NewWorkflowProcessor(
	updater WorkflowUpdater,
	repo repo.Repo,
) async.TaskHandler {
	return &WorkflowProcessor{
		updater: updater,
		repo:    repo,
	}
}

func (s *WorkflowProcessor) ProcessTask(ctx context.Context, task *asynq.Task) error {
	log.Info(ctx, "Started processing workflow auto assign task")

	verified, err := async.VerifyTaskPayload(ctx, task.Payload())
	if err != nil {
		log.Error(ctx, "Failed to verify task payload", err)
		return errs.Wrap(ErrRunningTask, err)
	}

	payload, err := asyncUtils.ParseTaskPayload(verified)
	if err != nil {
		log.Error(ctx, "Failed to parse task payload", err)
		return errs.Wrap(ErrRunningTask, err)
	}

	workflowID, err := uuid.ParseBytes(payload.Data)
	if err != nil {
		log.Error(ctx, "Failed to parse task payload data", err)
		return errs.Wrap(ErrRunningTask, err)
	}

	ctx = payload.InjectContext(ctx)

	defer func() {
		if r := recover(); r != nil {
			log.Error(ctx, "Panic occurred while processing workflow auto assign task", nil,
				slog.Any("panic", r),
			)

			updateErr := s.putWorkflowInFailedState(ctx, workflowID, "internal error when assigning approvers")
			if updateErr != nil {
				log.Error(ctx, "Failed to put workflow in failed state after panic", updateErr)
			}
		}
	}()

	workflow, err := s.updater.AutoAssignApprovers(ctx, workflowID)
	if err != nil {
		log.Error(ctx, "Failed to auto assign approvers", err)

		updateErr := s.putWorkflowInFailedState(ctx, workflowID, err.Error())
		if updateErr != nil {
			log.Error(ctx, "Failed to put workflow in failed state after error", updateErr)
		}

		return errs.Wrap(ErrRunningTask, err)
	}

	log.Info(ctx, "Auto assigned approvers to workflow",
		slog.String("workflowId", workflow.ID.String()),
		slog.String("status", workflow.State.String()))

	return nil
}

func (s *WorkflowProcessor) TaskType() string {
	return config.TypeWorkflowAutoAssign
}

func (s *WorkflowProcessor) Role() constants.InternalRole {
	return constants.InternalTaskWorkflowApproversRole
}

func (s *WorkflowProcessor) putWorkflowInFailedState(
	ctx context.Context,
	workflowID uuid.UUID,
	failureReason string,
) error {
	workflow := &model.Workflow{
		ID: workflowID,
	}

	_, err := s.repo.First(ctx, workflow, *repo.NewQuery())
	if err != nil {
		return err
	}
	workflow.State = model.WorkflowStateFailed
	workflow.FailureReason = failureReason

	return s.repo.Transaction(ctx, func(ctx context.Context) error {
		_, err := s.repo.Patch(ctx, workflow, *repo.NewQuery())
		if err != nil {
			return err
		}

		return s.updater.HandleTerminalWorkflow(ctx, workflow)
	})
}
