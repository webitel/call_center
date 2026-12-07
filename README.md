# call_center

### Shared Email distributor

Email assignment runs in the generic `cc_distribute` cycle: Email queues are
queue type 11 in the common stage 1 and stage 2 of `cc_sys_distribute`
(`cc_sql` 1.5), after calls, chats and tasks, with the same reserved agents. See
[How emails are assigned](#how-emails-are-assigned).

| File in `store/sqlstore/migration/26.dev/` | Purpose |
|---|---|
| `email_shared_distributor_prepare.sql` | Priority 0–2147483647, `cc_email_high_priority()`, Email idle metadata, web presence, apply adapter |
| `email_shared_distributor_runtime.sql` | Type 11 in `cc_distribute_stage_1`, `cc_distribute(boolean, integer)`; drops `cc_email_distribute`, its stage 1, the old head function and agent cursor |

Apply them after `cc_sql` 1.5 in the [runbook order](docs/email-routing-upgrade.md#shared-distributor-upgrade).
`call_center-schema.sql` already contains the final definitions for a clean
installation.

Apply shared prepare and runtime from this EM-23 branch with the matching
`cc_sql` 1.5 before `email_attempt_lifecycle.sql`. Lifecycle adds version/outbox,
Strategy metric hooks and last-released-agent fallback without reinstalling the
shared objects. Follow the [EM-23 runbook](docs/email-routing-upgrade.md#em-23-shared-distributor-upgrade).
Do not apply EM-21 files over an existing EM-23 schema. Clean schema already
contains the final EM-23 objects.

Priority is a nonnegative int32; High is temporarily 10 until the business value
is set. Internal and external state stays `waiting`. `enable_omnichannel` and web
presence apply to Email as to queue types from 6: without omnichannel a letter
in work blocks other channels and vice versa. `Intercept` does not touch Email
attempts.

Each of the EM-23 apply/try_assign functions has one signature with default
empty failed-pair arrays.
EM-24 publisher/synchronization and durable route/replay remain pending.
Keep distribution and lifecycle flags off
until the complete compatible release passes its verification.

### Email routing update: historical verification

The 2026-10-23 snapshot used priority 0–100 and four literal High-10 routing
sites in both `email_routing_update.sql` and the full schema. Step 7.2.1 checked
that snapshot on clean and upgrade paths, including repeat application and
Email-function parity. Historical 4.4 results cover the earlier High-100
snapshot. Neither result certifies the shared-distributor transition.

Default priority remains 0; boosts never lower a larger Flow priority. Granted
Extra permission and the no-implicit-Sticky-history rule remain unchanged.
Resume/direct transfer use of Extra remains the existing technical policy.
Do not bulk-rewrite weight 100: it may come from Flow.

Implementation steps 4.1–4.3 cover storage, extended JoinQueue, base/Extra
assignment, explicit-candidate Sticky and cross-queue priority selection.
They are not rollout acceptance. The agreed narrowed component verification
4.4 was completed on 2026-10-23 using PostgreSQL 18.6: local clean/upgrade,
routing/Sticky/capacity checks, bounded EXPLAIN measurements and deterministic
multi-cycle and status/limit races. Extended load/fairness, concurrency and full
Call/Chat/IM/Task end-to-end regression remain mandatory production gates;
the local step-7 scope was narrowed as recorded below. Keep inbound polling
and `email_distribution` off in production until
those gates and the remaining release prerequisites pass. No production-ready
performance or starvation guarantee is claimed by the component checks.

### Local verification summary — 2026-10-23

- 7.2.2: actual RabbitMQ → Inbox → Flow → CC gRPC → allocator passed routing,
  replay and error checks. Online RPC also passed in a separate repeat with
  two existing `26.08/1.sql` function definitions temporarily applied in the
  isolated database; the original definitions were restored afterward.
- Known prerequisite: the full schema still has an old Online login call and
  `skill_preset` references. It is not aligned with those two migration
  functions. No repair was made; a successful repeat does not prove the
  unmodified clean schema supports Online. Resolve before clean rollout.
- Narrowed 7.3: 20 agents, 8 nonempty queues, 2,000 waiting letters; three
  cycles made 120 assignments without slot overflow (143–299 ms per cycle,
  including harness assertions). One-slot concurrent allocator check passed.
  This is not sustained-load/fairness or production performance acceptance.
- Local 7.4: 12 Chat/Rabbit tests, actual Agent API and eight Task-store cases
  passed. Two Email assignments preserved exact non-Email attempts, channel
  rows and Queue-view rows. Generic `cc_distribute` executed with `cc_sql`.
  Existing Task assignment explicitly ignores active Email in its busy guard;
  tested non-Email guards remain unchanged. This is not full channel E2E.

Local stack: PostgreSQL 18.6 / TimescaleDB 2.30.2 / `cc_sql` 1.4, isolated
fixtures, AMD64 emulation. Production parity is not established. Baseline
Call-manager limitations and Flow/engine findings remain unresolved; no blanket
baseline acceptance or rollout/merge approval is implied. Workspace evidence:
`tmp/Emails_Routing_Step7_2_1_Verification.md`,
`tmp/Emails_Routing_Step7_2_2_Online_Verification.md`,
`tmp/Emails_Routing_Step7_3_Verification.md`,
`tmp/Emails_Routing_Step7_4_Verification.md`; these are workspace artifacts,
not files shipped with this service repository. The routing update plan lists
remaining review and production gates. Keep production polling/allocator off.

The primary verification environment must use production-compatible `cc_sql`
and TimescaleDB; record exact versions and any environment differences. PG16
is optional only if supporting it is a separately confirmed requirement, not
the acceptance gate or a replacement for PostgreSQL 18.6 verification.

`EmailJoinToQueue` accepts `priority` (0–2147483647, default 0), `sticky_agent_id`
(default 0: no candidate), `extra_email_count` (per-letter permission, default
false) and `from_address` (initial inbound From). Negative priority is
rejected before writes with gRPC `InvalidArgument` and stable ID
`store.sql_member.email_join.invalid_priority`. The
`int32` field bounds the upper end. Apply the SQL preparation before deploying
the updated service, then deploy Flow; an older SQL function still rejects
priority above 100.
Negative `sticky_agent_id` returns `InvalidArgument` with the existing generic
ID `store.sql_member.email_join.invalid` (`EmailJoinInvalidArguments`), also
used by the SQL-store mapping for invalid arguments; no new error ID is added.
The address is trimmed and lowercased, and an unusable address produces no
`destination.number` lookup key. The Thread ID remains in `destination.thread_id`.

A join for an already active Thread returns that attempt without changing its
routing; joins are not journaled by event, so a repeat after the attempt ended
creates a new one. Sticky candidates must match
the domain, team, enabled skills and allowed Email channel; limits and online
presence are separate allocator checks, not permanent eligibility conditions.

Agent `email_count` defaults to 1 for new database records; existing values are
preserved. `extra_email_count` defaults to 0. Both are nonnegative `smallint`
limits. Attempts separately store `email_extra_allowed` and nullable
`email_slot_type` (`base`/`extra`); an unassigned waiting attempt occupies no slot.
`SaveToHistory` preserves `destination`, including `destination.number`, using
its unchanged column mapping. Extra permission and slot type remain only on
current attempts; they are not added to history.

See [the upgrade runbook](docs/email-routing-upgrade.md) before applying the
updated schema. Do not rerun only the original EM-21 migrations after this update.

L4 follow-up: the full schema includes the two Email address indexes
`cc_member_attempt_email_number_idx` and `cc_member_attempt_history_email_number_idx`.
Existing installations apply `26.dev/email_last_bridged_indexes.sql` with psql
outside a transaction after routing update/validation. It builds the history
index concurrently and recovers an interrupted invalid one; see the runbook for
precautions.
Only L4 is included: no Extra-head index (L1) or head cache (P1-1).
The index definitions have prior cloud-test evidence; this local follow-up and
its recovery script have not been rerun, as requested. Earlier local catalog
parity results describe the snapshot before these two indexes, not this revision.

## Inbound Email distribution

An Inbound Email Queue (queue type 11) receives email-service Threads through
`EmailJoinToQueue`, called by the `joinQueue` application of `flow_manager`. The
call creates a new `waiting` Email attempt (`channel = 'email'`) or returns the
existing active attempt of the Thread, which may already be assigned, and
returns immediately. Agents are assigned later and asynchronously by the generic
distribution cycle. `call_center` then keeps the lifecycle of the attempt until it
leaves to `cc_member_attempt_history`.

### How emails are assigned

Every instance calls `call_center.cc_distribute` at `polling_interval`; the
generic advisory lock lets one instance work. With `email_distribution` on, the
cycle also prepares Sticky letters and passes the Email batch to the same C call
(`cc_sys_distribute(boolean, integer)`); off, it is the generic cycle only.

Sticky upkeep visits at most 16 queues with waiting Sticky letters per cycle,
with at most `min(email_distribution_queue_batch, 128)` actionable updates per
visited queue. Upkeep may take several cycles.

The LOGGED `cc_email_distribution_cursor` retains only the last maintenance
queue ID (and singleton key). Its position survives call_center restart and is
updated once with the transaction. It neither
orders assignments nor stores operators, attempts or slots. The runtime migration
removes the old head function and agent cursor after replacing their caller;
clean schema omits both. PostgreSQL crash/failover durability of the UNLOGGED
attempt table is unchanged.

`cc_sys_distribute` chooses Email pairs after the generic ones, with the same
per-call reservations: an agent gets at most one item per call.
Queue order is domain, queue priority descending, the oldest waiting letter,
then queue ID. Team Strategy orders eligible agents; their letter is selected
by the letter cursor (effective Sticky, base/Extra) by waiting seconds
from persisted `joined_at` plus effective priority, then `joined_at`/attempt ID.
The score uses numeric arithmetic. Queue FIFO/LIFO/Strict FIFO do not apply.

`cc_distribute` prepares selected Sticky attempts under the existing helper's
locks; a routing-field change leaves the letter for the next cycle. Only `cc_email_apply_distributed`/`cc_email_try_assign` can apply
the selected pair, with authoritative eligibility/capacity checks and metric
refresh in the same transaction. C selection itself does not occupy a slot.

`email_distribution_queue_batch` caps assignments from each queue in one cycle;
Email picks of one call stop after 100 ms and continue in the next cycle. A letter
released by an agent goes back to that agent only when no other available agent
(presence, Sticky, slot, not yet reserved in the call) can take it.
call_center restart does not reset persisted waiting, ownership, slots or
Sticky deadlines.

Candidate/capacity calls, effective Sticky and the assignable-age query can
still scan substantial backlogs. Bounded outputs do not establish bounded work
or full fairness. EXPLAIN/load/concurrency checks remain step-6 rollout gates.

A queue assigns only while its calendar is open. Missing/invalid calendars or
no enabled skills keep letters waiting.
Queue priority remains ahead of age; the shared score applies within the
selected agent's eligible letters, without a Sticky-first boost.

An agent can take an email of the queue when the agent is:

- `online` with the `email` channel online and web presence, and `email` is in
  `allow_channels`;
- in the queue team, if the queue has one;
- holding a matching enabled skill within the capacity range of the queue, also
  allowed by the online skill preset of the agent, if any;
- below the base limit `email_count`, or below `extra_email_count` when that
  letter has `email_extra_allowed`. A zero base limit does not disable Extra.
  Offered, active and post-processing emails count; postponed emails do not.

Base and Extra use separate counts of unfinished assigned Email attempts across
all queues. Each new assignment chooses base first, otherwise permitted Extra;
freeing a base slot never promotes an already assigned Extra email. Both limits
may be lowered without releasing existing assignments. An unclassified active
assignment makes new capacity checks fail closed rather than disappearing from
the count.

With `payload.email_auto_release_sec` of the queue above `0`, the offer gets a
deadline, read at assignment, so a later change of the queue applies to new
offers only. An email whose offer expired goes first to another agent and back
to the same one only when no other agent can take it.

Among eligible agents the configured Team Strategy applies as for chats, then
`last_offering_at` (NULL first). For Email `longest-idle-agent` counts idle time
from `email_idle_since`. EM-23 Take/release metric hooks still require step 5. Assignment locks the agent before
its Email channel, retains a matching skill pair/online preset, and rechecks
presence and per-letter capacity. One conditional update sets `offering`, agent,
team and `email_slot_type`; only a successful update changes channel
`last_offering_at`. Channel `state` and `attempt_id` do not change. A failed
assignment does not mark the agent unusable for later Extra-enabled letters.

The queue view's Email `free` counter reflects potential base or Extra capacity,
not a guarantee that a particular letter may use Extra. The allocator checks
the actual letter permission and does not use that counter as authority.

Sticky requires queue `sticky_agent` and an explicit eligible candidate from
JoinQueue. No candidate means general routing: neither JoinQueue nor the
allocator searches Thread history, and `email_sticky_history_sec` no longer
controls that lookup. Flow's Email `lastBridged` supplies the candidate separately.

Permanent eligibility is domain/team/allowed Email/enabled skills, without a
numeric limit or online-state predicate. No configured slot type for this letter
(zero base and either no Extra permission or zero Extra limit) cancels Sticky
immediately without raising priority. A permanently ineligible candidate also
falls back without a new priority increase.

For an eligible candidate with a configured slot type, R1–R8 apply:

- Sticky disabled or no candidate: general routing, unchanged priority (R1/R2).
- Online with online Email channel, web presence and a permitted free slot:
  assign (R3/R6).
- Online but all permitted slots occupied, or busy in another channel without
  `enable_omnichannel`: wait until timeout (R4/R7).
- Unavailable (not online, Email channel offline or no web presence) and
  `payload.sticky_ignore_status` absent/false: immediately fall
  back with `greatest(priority, 10)` (R5). This changes original EM-21, which
  also waited for offline candidates by default.
- Unavailable and `payload.sticky_ignore_status = true`: wait for online state
  and capacity until timeout (R8). Timeout falls back with `greatest(priority, 10)`.

R3/R6 identify the permitted Sticky recipient, not a scheduling override.
Sticky competes with that candidate's other eligible letters by waiting seconds
plus effective priority, with joined_at/ID ties.
Higher-priority general work can go first, so Sticky may time out even if its
candidate was previously online with a free slot. Serving Sticky ahead of higher
priority would require a separate business decision; no such boost is applied.

Waiting keeps the Flow priority and occupies no slot. `sticky_until` starts once
in an open calendar, using `payload.sticky_agent_sec` (default 30 seconds).
All Email routing helpers read it through `cc_email_sticky_wait_sec`: a JSON
number with an integral value in the signed-int32 range is accepted; positive
values are used as seconds, and zero/negative values normalize to 0 (no wait).
Missing/null keys, other JSON types, fractional values and values outside
-2147483648–2147483647 fall back to 30 seconds without failing the cycle.
Explicit zero/valid negative seconds allow only an immediate available-candidate
opportunity, not continued capacity waiting; an unsuccessful opportunity falls
back on the next upkeep pass. Restart never extends a recorded deadline, and
calendar closure does not pause it. No assignments happen outside the calendar;
expiry is resolved when the queue next opens. Fallback never restarts candidate
lookup, and the former candidate may still win normal routing later.

### Email attempt lifecycle

| State | Agent | Slot | Leaves by |
|---|---|---|---|
| `waiting` | none | no | assignment |
| `offering` | assigned | yes | Take, Return, auto-release, logout |
| `active` | assigned | yes | Postpone, Complete, Return, logout |
| `postponed` | kept | no | Resume, wake-up, deadline, Return, logout |
| `processing` | kept | yes | Complete, new email, deadline |
| `leaving` | kept | no | moved to history by `SaveToHistory` |

Every return to the queue (Return, auto-release, logout or auto-offline, a
wake-up or deadline without a slot) keeps the attempt and its `joined_at`, so
waiting time and SLA do not restart, makes it High (`greatest(priority, 10)`) and drops
its agent. Its sticky decision is already made. Only a postponed email that
cannot go back to its agent keeps it as Sticky candidate, by the rules above:
the queue is sticky, the agent is eligible, has a slot type for the email and
is online or `sticky_ignore_status` is set. The email is High in either case;
the Sticky timer starts once in an open calendar.

Agents and Flows change an attempt through `cc.MemberService`:

- `EmailAttemptTake` — `offering` to `active`;
- `EmailAttemptPostpone` — `active` to `postponed` until `postponed_until`
  (Unix ms) or for `postpone_for_sec`, at most `payload.email_postpone_max_sec`
  ahead (30 days by default) and within `email_postponed_count` of the agent
  (unset means no limit, `0` disables postponing);
- `ResumeAttempt` with the Email fields — `postponed` to `active` when the agent
  and its `email` channel are online, it may take emails of the queue as for
  the allocator (skills of its online preset included) and has a free slot (base
  first, Extra only with the email's Extra permission); otherwise nothing
  changes;
- `EmailAttemptReturn` — `offering`, `active` or `postponed` back to the queue;
- `EmailAttemptComplete` — `active` to `processing` when the queue has
  `processing` (deadline `processing_sec`), otherwise to `leaving` with result
  `processed`; `processing` to `leaving` with `processed`;
- `AttemptRenewalResult` with the Email fields — extends the `processing`
  deadline, within the prolongations of the queue.

An agent sends `attempt_id`, `agent_id`, `expected_version` and `command_id`; a
Flow sends `email_event_id` only (Postpone and Resume), and `call_center` finds
the attempt of the Thread. `call_center` tells the form by the fields, keys a
Flow command by `<email_event_id>:<operation>` and refuses mixed forms. A
command applies only to the current `version`; a repeated `command_id` returns
the first response with `replayed`, the same id with other arguments is a
conflict. A transition takes the agent, its `email` channel and the attempt in
this order when it may take a slot, so slots and the postponed limit are never
exceeded.

Every transition writes the full attempt to `cc_email_attempt_outbox` in its
transaction; `sequence` is the `projection_version` of the Thread. Nothing
publishes the outbox yet.

| Error id | gRPC code |
|---|---|
| `cc.email_attempt.invalid_argument` | `InvalidArgument` |
| `cc.email_attempt.not_found` | `NotFound` |
| `cc.email_attempt.wakeup_required`, `owner_mismatch`, `invalid_state`, `agent_offline`, `agent_ineligible` | `FailedPrecondition` |
| `cc.email_attempt.version_conflict`, `serialization_conflict`, `deadlock` | `Aborted` |
| `cc.email_attempt.command_id_conflict`, `cc.email_wakeup.event_conflict` | `AlreadyExists` |
| `cc.email_attempt.slot_exhausted`, `postponed_limit_exhausted`, `prolongation_exhausted` | `ResourceExhausted` |
| `cc.email_attempt.lock_timeout`, `unavailable` | `Unavailable` |
| `cc.email_attempt.app_error` | `Internal` |

Command locks wait at most `email_command_lock_timeout`.

### Wake-up by a new email

`flow_manager` calls `EmailWakeUp` for every inbound email event before its
Flow, also without one. A `postponed` attempt of the Thread goes back to work
when the allocator could give it to its agent, with the slot chosen as on
Resume, otherwise to the queue (`woken` or `queued`); a `processing` one goes
back to `active` (`reopened`). Other states give `noop`, a Thread without an
attempt `not_active`. `cc_email_wakeup` keeps the result of every event and is
never cleaned, so a repeated event returns it and wakes nothing; an event of
another Thread is `cc.email_wakeup.event_conflict`. The Flow applications
`postpone` and `resume` work only after the wake-up of their event. `resume`
changes nothing when that wake-up left the attempt `active` and no `postpone` of
the event followed (`projection_version` 0); `cc_email_wakeup` keeps this
response, so a repeat returns it with `replayed`. If the attempt changed after
the wake-up before the first such `resume`, it is `invalid_state`.

### Deadlines, logout and auto-offline

With `email_lifecycle` enabled, every instance runs a watcher like the
allocator: one short transaction per cycle on database time, so a restart
changes no deadline. A cycle returns expired offers to the queue, moves expired
`processing` to `leaving` with result `processing_timeout` and wakes expired
postponed emails as a new email would, without `cc_email_wakeup`. It also
returns the emails of agents whose `status` is `offline` but still hold some,
for example when another path set the status. Each kind takes at most
`email_lifecycle_batch` rows, earliest first; a row locked by another
transaction waits for the next cycle, so several instances do not repeat a
transition.

Logout and auto-offline call `cc_agent_set_offline` instead of `SetStatus`.
When the status really changes to `offline`, the `offering`, `active` and
`postponed` emails of the agent go back to the queue in the same transaction;
`processing` stays until its result or deadline. An attempt in `wait_agent`
keeps the status and the emails, as before; this is logged with the outcome
`status_not_changed_wait_agent`, while the cache and the offline event of the
agent are still updated, as before. `pause` and `break_out` return nothing.

### Compatibility

Email attempts have no node, member, resource or `agent_call_id`, so
`GetTimeouts`, `CleanAttempts`, `GetChannelTimeout`, `RenewalProcessing` and
the reporting of other channels do not touch them, and `SaveToHistory` moves a
`leaving` Email attempt with the usual columns. `DistributeInfoByUserId` of
`engine` reports an agent holding an email as distributing, so a call with
`cancel_distribute` sends `CancelAgentDistribute`, which cancels call attempts
only. `cc_agent_set_channel_waiting` for `email` refuses while the agent holds
an unfinished email, as for other channels.

### Configuration

| Flag | Environment | Default | Meaning |
|---|---|---|---|
| `email_distribution` | `EMAIL_DISTRIBUTION` | `false` | Include Email queues in the distribution cycle |
| `email_distribution_queue_batch` | `EMAIL_DISTRIBUTION_QUEUE_BATCH` | `50` | Assignments per queue in one cycle |
| `email_lifecycle` | `EMAIL_LIFECYCLE` | `false` | Run the lifecycle watcher |
| `email_lifecycle_interval` | `EMAIL_LIFECYCLE_INTERVAL` | `1s` | Pause between watcher cycles |
| `email_lifecycle_batch` | `EMAIL_LIFECYCLE_BATCH` | `100` | Due attempts of each kind in one cycle |
| `email_lifecycle_lock_timeout` | `EMAIL_LIFECYCLE_LOCK_TIMEOUT` | `1s` | `lock_timeout` of a watcher cycle |
| `email_lifecycle_statement_timeout` | `EMAIL_LIFECYCLE_STATEMENT_TIMEOUT` | `10s` | `statement_timeout` of a watcher cycle |
| `email_command_lock_timeout` | `EMAIL_COMMAND_LOCK_TIMEOUT` | `1s` | `lock_timeout` of an Email command or wake-up |

Queue `payload` keys: `email_auto_release_sec` (`0` or unset keeps an offer; an
invalid value counts as unset),
`email_postpone_max_sec` (default 2592000), `sticky_agent_sec` (default 30) and
`email_sticky_history_sec`; they are whole seconds, and an invalid value of any
of them counts as unset. Agents have `email_count` and `email_postponed_count`.

Startup fails when Email is on and the queue batch is not positive, a lifecycle
batch is not positive, a lifecycle duration is below 1 ms or its lock timeout is
not below its statement timeout.

A watcher cycle with transitions is logged at info level, other cycles at debug
level, with `released`, `processing_timeouts`, `postponed_woken`,
`postponed_queued`, `offline_returned`, `lock_skipped` and the latency. Warnings
and failures are logged at most once in 5 minutes; after a failure the watcher
backs off up to 1 minute.

A watcher cycle with transitions is logged at info level, other cycles at debug
level, with `released`, `processing_timeouts`, `postponed_woken`,
`postponed_queued`, `offline_returned`, `lock_skipped` and the latency; its
failures and time limit are logged like those of the allocator.

### Rollout and limits

Follow the EM-23 path in the [runbook](docs/email-routing-upgrade.md): binary and
extension 1.5, EM-21 shared prepare/runtime, then lifecycle and compatible
engine/call_center/Flow. Lifecycle contains metric hooks, pair-scoped retries and
the EM-23 C cycle; its guard requires the shared prerequisites. Do not replay
EM-21 files afterward. EM-24 integration is still pending; flags remain off until
the complete compatible release and approved verification.

`cc_member_attempt` is an unlogged table. A restart of `call_center` keeps the
attempts, but a crash or failover of PostgreSQL loses them, together with the
`waiting`, assigned and postponed emails and their deadlines. The logged
`cc_email_wakeup` and `cc_email_attempt_outbox` still refer to the lost attempts.
