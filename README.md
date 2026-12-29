# call_center

## Email distribution

Inbound Email Queues (queue type 11) are distributed to agents by the generic
`cc_distribute` cycle. It is off by default.

To enable it:

1. Install the `cc_sql` 1.5 extension on every PostgreSQL server and run
   `ALTER EXTENSION cc_sql UPDATE TO '1.5'`.
2. A clean installation gets the Email schema from `call_center-schema.sql`.
   An existing database applies, after the release migrations including `WTEL-10766.sql`, `WS-110.sql` and
   `WTEL-11204.sql`, and before one more run of `WMSG-553.sql`, which patches `cc_distribute_stage_1`,
   in order, from `store/sqlstore/migration/26.dev/`:
   `email_queue_join.sql`, `email_distribution.sql`, `email_last_bridged_indexes.sql`,
   `email_attempt_lifecycle.sql`, `email_status_sync.sql`, `email_service_inbox.sql`,
   `email_service_inbox_accepted_by.sql`, `email_route.sql`, `email_attempt_transfer.sql`,
   `email_quick_replies.sql`.
   `email_last_bridged_indexes.sql` uses `CREATE INDEX CONCURRENTLY`, so run it outside a transaction.
3. Deploy email-service, every `call_center` node and engine, then `flow_manager`. Set
   `EMAIL_DISTRIBUTION=true` and `EMAIL_LIFECYCLE=true`, and `EMAIL_ATTEMPT_PUBLISHER=true` last.

| Flag | Environment | Default | Meaning |
|---|---|---|---|
| `email_distribution` | `EMAIL_DISTRIBUTION` | `false` | Include Email queues in the distribution cycle |
| `email_distribution_queue_batch` | `EMAIL_DISTRIBUTION_QUEUE_BATCH` | `50` | Assignments per queue in one cycle |
| `email_lifecycle` | `EMAIL_LIFECYCLE` | `false` | Run the lifecycle watcher |
| `email_lifecycle_interval` | `EMAIL_LIFECYCLE_INTERVAL` | `1s` | Pause between watcher cycles |
| `email_lifecycle_batch` | `EMAIL_LIFECYCLE_BATCH` | `100` | Due attempts of each kind in one cycle |
| `email_lifecycle_lock_timeout` | `EMAIL_LIFECYCLE_LOCK_TIMEOUT` | `1s` | `lock_timeout` of a watcher cycle |
| `email_lifecycle_statement_timeout` | `EMAIL_LIFECYCLE_STATEMENT_TIMEOUT` | `10s` | `statement_timeout` of a watcher cycle |
| `email_command_lock_timeout` | `EMAIL_COMMAND_LOCK_TIMEOUT` | `1s` | `lock_timeout` of an Email command, wake-up or join |
| `email_attempt_publisher` | `EMAIL_ATTEMPT_PUBLISHER` | `false` | Publish `cc_email_attempt_outbox` to email-service |
| `email_attempt_publisher_interval` | `EMAIL_ATTEMPT_PUBLISHER_INTERVAL` | `1s` | Pause between publisher cycles |
| `email_attempt_publisher_batch` | `EMAIL_ATTEMPT_PUBLISHER_BATCH` | `100` | Rows claimed in one cycle |
| `email_attempt_publisher_lease` | `EMAIL_ATTEMPT_PUBLISHER_LEASE` | `30s` | Lease of claimed rows |
| `email_attempt_publisher_confirm_timeout` | `EMAIL_ATTEMPT_PUBLISHER_CONFIRM_TIMEOUT` | `5s` | Bounds connecting, each network write and the broker confirm of one row |
| `email_attempt_outbox_retention` | `EMAIL_ATTEMPT_OUTBOX_RETENTION` | `168h` | Age of published rows without `command_id` to delete |
| `email_attempt_outbox_command_retention` | `EMAIL_ATTEMPT_OUTBOX_COMMAND_RETENTION` | `720h` | Age of published rows of commands to delete; at least `24h` and `EMAIL_EVENTS_RETENTION` of flow_manager |

Startup fails when Email distribution is on and the queue batch is not positive, a lifecycle
batch is not positive, a lifecycle or publisher duration is below 1 ms, its lock timeout is not
below its statement timeout or the publisher lease is not longer than its confirm timeout,
or the command retention is below 24 hours while the publisher is on.
