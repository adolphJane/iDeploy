ALTER TABLE deployment_targets ADD COLUMN compose_runtime_path TEXT NOT NULL DEFAULT '';
ALTER TABLE deployment_releases ADD COLUMN promoted_from_id TEXT NOT NULL DEFAULT '';


CREATE TRIGGER track_compose_runtime_configuration
AFTER UPDATE OF compose_runtime_path, database_connection_id ON deployment_targets
WHEN NEW.workload_kind = 'compose'
    AND (NEW.compose_runtime_path IS NOT OLD.compose_runtime_path OR
        (NEW.compose_runtime_path <> '' AND NEW.database_connection_id IS NOT OLD.database_connection_id))
    AND NEW.environment_revision = OLD.environment_revision
BEGIN
    UPDATE deployment_targets SET environment_revision = environment_revision + 1 WHERE id = NEW.id;
END;

CREATE TRIGGER track_compose_runtime_database_endpoint
AFTER UPDATE OF host, port, database_name ON database_connections
WHEN NEW.host <> OLD.host OR NEW.port <> OLD.port OR NEW.database_name <> OLD.database_name
BEGIN
    UPDATE deployment_targets SET environment_revision = environment_revision + 1
    WHERE database_connection_id = NEW.id AND workload_kind = 'compose' AND compose_runtime_path <> '';
END;

DROP TRIGGER cancel_queued_deployment_release;
CREATE TRIGGER cancel_queued_deployment_release
AFTER UPDATE OF status ON jobs
WHEN OLD.status = 'queued' AND NEW.status = 'canceled'
    AND NEW.type IN ('deployment.release', 'deployment.resume', 'deployment.rollback', 'deployment.promote')
BEGIN
    UPDATE deployment_releases
    SET status = 'canceled', detail = '发布任务在开始前取消', finished_at = NEW.finished_at
    WHERE status = 'queued'
        AND (job_id = NEW.id OR (job_id IS NULL AND id = CASE
            WHEN json_valid(NEW.payload) THEN json_extract(NEW.payload, '$.releaseId') END));
END;
