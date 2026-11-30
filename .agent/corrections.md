## 2026-11-29: Preserve UTF-8 wire text

- Rule: In wire-format tests, spell expected text independently of the producer constant so an encoding change fails the test.
- Level: 2. The runtime bytes can still change, so the record comparison detects drift.
- Enforced by: TestLongLineKeepsPrefixAndNextRecord checks the original ellipsis in the emitted record.
- Proven: The test failed with the mojibake in 52dfb87 and passes with the restored suffix.
- Existing violations: One fixed. None baselined.
- Source edits on Windows must read and write UTF-8 explicitly. The sweep read Go source using Python's default Windows encoding and wrote it as UTF-8, turning the ellipsis into three unintended characters.

## 2026-11-29: Track local JSON member names in the ownership guard

- Rule: In agent JSON readers and request planning, derive member names from the shared API contract so a producer tag change reaches every reader.
- Level: 2. The AST guard checks member uses, including single-write local bindings. Each local-format exception belongs to one declaration and has a bounded count.
- Enforced by: TestAgentJSONMemberOwnership, TestMemberOwnershipDetectsLocalSpellings and TestMemberOwnershipLimitsExceptions.
- Proven: The production guard reported history and dry-run literals. The in-memory tests reproduced the missed references and exception scope before the fix.
- Existing violations: Two reader sites fixed. None baselined.

## 2026-11-30: Resolve cross-file map keys in the ownership guard

- Rule: In the JSON member ownership guard, resolve local literal keys even when their map type is declared in a sibling file, because partial type checking can skip those identifiers.
- Level: 2. A regression test detects missed keys and checks shadowing; package declarations can still change.
- Enforced by: TestMemberOwnershipDetectsKeyWithSiblingMapType.
- Proven: The fixture reported no violation on cbda3ee and passes after lexical scope lookup.
- Existing violations: One guard regression fixed. None baselined.
- Follow-up: none.
