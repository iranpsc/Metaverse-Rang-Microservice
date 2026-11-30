-- migrate:up
CREATE TABLE citizen_unseen_events (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    user_id BIGINT UNSIGNED NOT NULL,
    event_type VARCHAR(32) NOT NULL,
    source_id BIGINT UNSIGNED NOT NULL,
    occurred_at DATETIME(6) NOT NULL,
    seen_at DATETIME(6) NULL,
    payload JSON NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY citizen_unseen_events_source (user_id, event_type, source_id),
    KEY citizen_unseen_events_queue (user_id, seen_at, occurred_at, id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- migrate:down
DROP TABLE citizen_unseen_events;
