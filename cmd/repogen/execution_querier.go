package main

import (
	"time"

	"github.com/google/uuid"
	"github.com/psyb0t/peen/internal/pkg/db/models"
)

type ExecutionQuerier interface {
	/*
		WITH RECURSIVE tree(id) AS (
			SELECT id FROM @@table
			WHERE session_id = @sessionID AND id = @executionID
			UNION
			SELECT child.id FROM @@table AS child
			INNER JOIN tree ON child.parent_execution_id = tree.id
			WHERE child.session_id = @sessionID
		)
		SELECT execution.id, execution.session_id, execution.state,
		       execution.workflow_execution_id, execution.event_count,
		       execution.control_revision
		FROM @@table AS execution
		INNER JOIN tree ON tree.id = execution.id
		WHERE execution.session_id = @sessionID
		ORDER BY execution.created_at ASC, execution.id ASC
	*/
	Subtree(sessionID, executionID uuid.UUID) ([]*models.Execution, error)

	// Search matches text inside context_json and the execution event
	// payloads through content_blobs too, because the store moves long values
	// of those columns into blobs and leaves references. matching_blob holds
	// every blob whose data contains the text and every blob that refers to
	// one of those, so a match any number of references deep reaches the
	// execution that holds the top reference. The match ignores case for
	// ASCII letters only, because
	// SQLite's built-in lower folds nothing else and no ICU extension is
	// loaded; other letters match in the case they were stored.
	/*
		WITH RECURSIVE matching_blob(hash) AS (
			SELECT blob.hash FROM content_blobs AS blob
			WHERE @text <> ''
			  AND instr(lower(CAST(blob.data AS TEXT)), lower(@text)) > 0
			UNION
			SELECT parent.hash FROM content_blobs AS parent
			INNER JOIN matching_blob
			  ON instr(CAST(parent.data AS TEXT), matching_blob.hash) > 0
		)
		SELECT execution.* FROM @@table AS execution
		WHERE execution.session_id = @sessionID
		  AND (@executionID = '' OR execution.id = @executionID)
		  AND (@parentID = '' OR execution.parent_execution_id = @parentID)
		  AND (@rootID = '' OR execution.root_execution_id = @rootID)
		  AND (@state = '' OR execution.state = @state)
		  AND (@fromTime IS NULL OR execution.created_at >= @fromTime)
		  AND (@toTime IS NULL OR execution.created_at < @toTime)
		  AND (@text = '' OR
		    instr(lower(execution.task), lower(@text)) > 0 OR
		    instr(lower(execution.context_json), lower(@text)) > 0 OR
		    EXISTS (
		      SELECT 1 FROM matching_blob
		      WHERE instr(execution.context_json, matching_blob.hash) > 0
		    ) OR
		    instr(lower(execution.pause_reason), lower(@text)) > 0 OR
		    EXISTS (
		      SELECT 1 FROM execution_events AS event
		      WHERE event.session_id = execution.session_id
		        AND event.execution_id = execution.id
		        AND (
		          instr(lower(event.payload_json), lower(@text)) > 0 OR
		          EXISTS (
		            SELECT 1 FROM matching_blob
		            WHERE instr(event.payload_json, matching_blob.hash) > 0
		          )
		        )
		    ))
		ORDER BY execution.created_at DESC, execution.id DESC
		LIMIT @limit OFFSET @offset
	*/
	Search(
		sessionID uuid.UUID,
		executionID, parentID, rootID, state, text string,
		fromTime, toTime *time.Time,
		limit, offset int,
	) ([]*models.Execution, error)

	// PrunableExecutions lists the terminal executions whose last write is
	// before the cutoff and that still hold rows retention deletes: an event
	// or an activity no delivered inbox message points at. An execution with
	// none of those has been pruned, so the pass selects it no more. The
	// state and created_at range comes from the state index, and each
	// existence check from the execution index of its table. The cursor
	// (afterCreatedAt, afterID) pages past executions a pass could not prune.
	// Only id, session_id, and created_at are filled.
	/*
		SELECT execution.id, execution.session_id, execution.created_at
		FROM @@table AS execution
		WHERE execution.state IN ('completed', 'failed', 'cancelled')
		  AND execution.created_at < @before
		  AND (execution.created_at > @afterCreatedAt OR
		    (execution.created_at = @afterCreatedAt AND
		     execution.id > @afterID))
		  AND (
		    EXISTS (
		      SELECT 1 FROM execution_events AS event
		      WHERE event.execution_id = execution.id
		    ) OR EXISTS (
		      SELECT 1 FROM execution_activities AS activity
		      WHERE activity.execution_id = execution.id
		        AND NOT EXISTS (
		          SELECT 1 FROM execution_inbox_messages AS message
		          WHERE message.execution_id = execution.id
		            AND message.delivered_activity_id = activity.id
		        )
		    )
		  )
		  AND execution.updated_at < @before
		ORDER BY execution.created_at ASC, execution.id ASC
		LIMIT @limit
	*/
	PrunableExecutions(
		before, afterCreatedAt time.Time,
		afterID string,
		limit int,
	) ([]*models.Execution, error)
}
