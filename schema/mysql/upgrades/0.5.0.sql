DROP TABLE IF EXISTS
    resource_annotation,
    resource_label,
    config_map_annotation,
    config_map_label,
    cron_job_annotation,
    cron_job_label,
    daemon_set_annotation,
    daemon_set_label,
    deployment_annotation,
    deployment_label,
    endpoint_slice_label,
    ingress_annotation,
    ingress_label,
    job_annotation,
    job_label,
    namespace_annotation,
    namespace_label,
    node_annotation,
    node_label,
    persistent_volume_annotation,
    persistent_volume_label,
    pod_annotation,
    pod_label,
    pvc_annotation,
    pvc_label,
    replica_set_annotation,
    replica_set_label,
    secret_annotation,
    secret_label,
    service_annotation,
    service_label,
    stateful_set_annotation,
    stateful_set_label,
    selector;

-- The rows of these tables can't be linked to their resources without the
-- dropped link tables. The initial sync on startup fills them again.
DROP TABLE IF EXISTS annotation, label, service_selector;

CREATE TABLE annotation (
  uuid binary(16) NOT NULL,
  resource_uuid binary(16) NOT NULL,
  name varchar(317) COLLATE utf8mb4_unicode_ci NOT NULL,
  value mediumblob NOT NULL,
  PRIMARY KEY (uuid),
  INDEX idx_annotation_resource_uuid (resource_uuid) COMMENT 'Filter for annotations of a resource'
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE label (
  uuid binary(16) NOT NULL,
  resource_uuid binary(16) NOT NULL,
  name varchar(317) COLLATE utf8mb4_unicode_ci NOT NULL,
  value varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  PRIMARY KEY (uuid),
  INDEX idx_label_resource_uuid (resource_uuid) COMMENT 'Filter for labels of a resource'
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE service_selector (
  uuid binary(16) NOT NULL,
  service_uuid binary(16) NOT NULL,
  name varchar(317) COLLATE utf8mb4_unicode_ci NOT NULL,
  value varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  PRIMARY KEY (uuid),
  INDEX idx_service_selector_service_uuid (service_uuid) COMMENT 'Filter for selectors of a service'
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

ALTER TABLE service_pod
    ADD INDEX idx_service_pod_pod_uuid (pod_uuid) COMMENT 'Filter for links of a pod';

ALTER TABLE container
    ADD INDEX idx_container_pod_uuid (pod_uuid) COMMENT 'Filter for containers of a pod';

ALTER TABLE init_container
    ADD INDEX idx_init_container_pod_uuid (pod_uuid) COMMENT 'Filter for init containers of a pod';

ALTER TABLE sidecar_container
    ADD INDEX idx_sidecar_container_pod_uuid (pod_uuid) COMMENT 'Filter for sidecar containers of a pod';

ALTER TABLE endpoint
    ADD INDEX idx_endpoint_endpoint_slice_uuid (endpoint_slice_uuid) COMMENT 'Filter for endpoints of an endpoint slice';

ALTER TABLE ingress_rule
    ADD INDEX idx_ingress_rule_ingress_uuid (ingress_uuid) COMMENT 'Filter for rules of an ingress';

ALTER TABLE ingress_backend_service
    ADD INDEX idx_ingress_backend_service_ingress_uuid (ingress_uuid) COMMENT 'Filter for service backends of an ingress';

ALTER TABLE ingress_backend_resource
    ADD INDEX idx_ingress_backend_resource_ingress_uuid (ingress_uuid) COMMENT 'Filter for resource backends of an ingress';

ALTER TABLE config
    MODIFY COLUMN `key` enum(
        'notifications.url',
        'notifications.username',
        'notifications.password',
        'notifications.kubernetes_web_url',
        'notifications.icingaweb2_url',
        'prometheus.url',
        'prometheus.insecure',
        'prometheus.username',
        'prometheus.password'
    ) COLLATE utf8mb4_unicode_ci NOT NULL;

-- kubernetes_web_url pointed to the Kubernetes module, while icingaweb2_url is
-- the Icinga Web 2 base URL that event URLs starting with "kubernetes/" are
-- resolved against.
UPDATE config
    SET `key` = 'notifications.icingaweb2_url', value = REGEXP_REPLACE(value, '/kubernetes/?$', '')
    WHERE `key` = 'notifications.kubernetes_web_url';

ALTER TABLE config
    MODIFY COLUMN `key` enum(
        'notifications.url',
        'notifications.username',
        'notifications.password',
        'notifications.icingaweb2_url',
        'prometheus.url',
        'prometheus.insecure',
        'prometheus.username',
        'prometheus.password',
        'prometheus.token',
        'prometheus.token_file'
    ) COLLATE utf8mb4_unicode_ci NOT NULL,
    MODIFY COLUMN value text NOT NULL;

ALTER TABLE config_map
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_config_map_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted config maps';

ALTER TABLE cron_job
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_cron_job_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted cron jobs';

ALTER TABLE daemon_set
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_daemon_set_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted daemon sets';

ALTER TABLE deployment
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_deployment_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted deployments';

ALTER TABLE endpoint_slice
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_endpoint_slice_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted endpoint slices';

ALTER TABLE ingress
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_ingress_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted ingresses';

ALTER TABLE job
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_job_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted jobs';

ALTER TABLE namespace
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_namespace_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted namespaces';

ALTER TABLE node
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_node_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted nodes';

ALTER TABLE persistent_volume
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_persistent_volume_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted persistent volumes';

ALTER TABLE pod
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_pod_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted pods';

ALTER TABLE pvc
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_pvc_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted PVCs';

ALTER TABLE replica_set
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_replica_set_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted replica sets';

ALTER TABLE secret
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_secret_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted secrets';

ALTER TABLE service
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_service_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted services';

ALTER TABLE stateful_set
    ADD COLUMN deleted bigint unsigned NULL DEFAULT NULL,
    ADD INDEX idx_stateful_set_deleted (cluster_uuid, deleted) COMMENT 'Filter for purging soft-deleted stateful sets';

ALTER TABLE event
    DROP INDEX idx_event_created,
    ADD INDEX idx_event_created (cluster_uuid, created) COMMENT 'Filter for deleting old events';

-- Give every icinga_state column the values and order that job and pod already use.
ALTER TABLE container
    MODIFY COLUMN icinga_state enum('pending', 'ok', 'warning', 'critical', 'unknown') COLLATE utf8mb4_unicode_ci NOT NULL;

ALTER TABLE init_container
    MODIFY COLUMN icinga_state enum('pending', 'ok', 'warning', 'critical', 'unknown') COLLATE utf8mb4_unicode_ci NOT NULL;

ALTER TABLE sidecar_container
    MODIFY COLUMN icinga_state enum('pending', 'ok', 'warning', 'critical', 'unknown') COLLATE utf8mb4_unicode_ci NOT NULL;

ALTER TABLE cron_job
    MODIFY COLUMN icinga_state enum('pending', 'ok', 'warning', 'critical', 'unknown') COLLATE utf8mb4_unicode_ci NOT NULL;

ALTER TABLE daemon_set
    MODIFY COLUMN icinga_state enum('pending', 'ok', 'warning', 'critical', 'unknown') COLLATE utf8mb4_unicode_ci NOT NULL;

ALTER TABLE deployment
    MODIFY COLUMN icinga_state enum('pending', 'ok', 'warning', 'critical', 'unknown') COLLATE utf8mb4_unicode_ci NOT NULL;

ALTER TABLE node
    MODIFY COLUMN icinga_state enum('pending', 'ok', 'warning', 'critical', 'unknown') COLLATE utf8mb4_unicode_ci NOT NULL;

ALTER TABLE replica_set
    MODIFY COLUMN icinga_state enum('pending', 'ok', 'warning', 'critical', 'unknown') COLLATE utf8mb4_unicode_ci NOT NULL;

ALTER TABLE stateful_set
    MODIFY COLUMN icinga_state enum('pending', 'ok', 'warning', 'critical', 'unknown') COLLATE utf8mb4_unicode_ci NOT NULL;

-- Container logs are stored in time chunks. Each existing row becomes the only
-- chunk of its container, starting at its last update.
ALTER TABLE container_log
    ADD COLUMN chunk_start bigint NOT NULL DEFAULT 0 AFTER pod_uuid,
    MODIFY COLUMN logs mediumtext NOT NULL;

UPDATE container_log SET chunk_start = last_update;

ALTER TABLE container_log
    ALTER COLUMN chunk_start DROP DEFAULT,
    DROP PRIMARY KEY,
    ADD PRIMARY KEY (container_uuid, chunk_start);

-- Complete container log chunks are compressed and sealed. The existing chunks
-- stay open and are sealed on the next startup.
ALTER TABLE container_log
    MODIFY COLUMN logs mediumblob NOT NULL,
    ADD COLUMN size int unsigned NOT NULL DEFAULT 0 AFTER logs,
    ADD COLUMN sealed enum('y', 'n') NOT NULL DEFAULT 'n' AFTER size,
    ADD INDEX idx_container_log_last_update (last_update) COMMENT 'Filter for deleting old container logs';

UPDATE container_log SET size = LENGTH(logs);

ALTER TABLE container_log
    ALTER COLUMN size DROP DEFAULT,
    ALTER COLUMN sealed DROP DEFAULT;

-- The last update of a container log chunk is now the timestamp of its last
-- log line in nanoseconds instead of milliseconds.
UPDATE container_log SET last_update = last_update * 1000000;

INSERT INTO kubernetes_schema (version, timestamp, success, reason)
    VALUES ('v0.5.0', UNIX_TIMESTAMP() * 1000, 'y', NULL);
