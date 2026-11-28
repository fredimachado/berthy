## 2026-11-29: Startup recovery identity
- Rule: When startup has the persisted operation for a recovery instruction, use the controller's operation logger so filtering by operation ID finds the instruction.
- Level: 2. Startup can also lack an operation row, so it needs both logger scopes.
- Enforced by: `TestRestartScopesPendingRecoveryNotice`.
- Proven: The test found no operation ID, kind or actor on the original record.
- Existing violations: 1 fixed, 0 baselined.
- Follow-up: None.

## 2026-11-29: Scheduler store diagnostics
- Rule: In scheduler journal messages, report the failed action and job name where available, since database errors can contain private text.
- Level: 2. The scheduler still needs the errors to decide how to handle failed writes.
- Enforced by: `TestSchedulerStoreFailureNoticesOmitDriverText`.
- Proven: Injected driver text reached all three original messages.
- Existing violations: 3 fixed, 0 baselined.
- Follow-up: None.
