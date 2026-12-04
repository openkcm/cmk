-- +goose Up
CREATE OR REPLACE VIEW workflow_task_view AS
SELECT wt.id,
       wt.workflow_id,
       wt.user_id,
       wt.approved,
       wt.assignee_role,
       wt.created_at,
       wt.completed_at,
       w.state         AS workflow_state,
       w.artifact_type,
       w.artifact_id,
       w.artifact_name,
       w.action_type,
       w.initiator_id,
       w.expiry_date,
       w.updated_at
FROM workflow_tasks wt
         JOIN workflows w ON wt.workflow_id = w.id;

-- +goose Down
DROP VIEW IF EXISTS workflow_task_view;
CREATE VIEW workflow_task_view AS
SELECT wt.id,
       wt.workflow_id,
       wt.user_id,
       wt.approved,
       wt.assignee_role,
       wt.created_at,
       wt.completed_at,
       w.state         AS workflow_state,
       w.artifact_type,
       w.artifact_id,
       w.artifact_name,
       w.action_type,
       w.initiator_id,
       w.expiry_date
FROM workflow_tasks wt
         JOIN workflows w ON wt.workflow_id = w.id;
