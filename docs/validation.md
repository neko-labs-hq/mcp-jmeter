# validate_test_plan — bounded validation

The `jmeter -n` CLI does **not** enter `RunMode.VALIDATION` just because
`testplan_validation.*` properties are passed. `validate_test_plan` therefore
parses a copy, creates a temporary JMX next to the source file, forces every
Thread Group to 1 thread/1 loop, converts Open Model Thread Groups into
finite Thread Groups, disables timers, and enables thread-group
serialization. The temporary JMX is always deleted in `finally`; JTL/log use
unique temporary names so existing validation artifacts are never deleted or
overwritten.

The tool fails closed on While/Runtime/ForEach/Include/Module controllers,
unsupported thread groups, non-HTTP samplers, JSR223/BeanShell/BSF, and JMeter
functions that can execute scripts. By default only GET/HEAD/OPTIONS are
allowed; POST/PUT/PATCH/DELETE require
`allow_state_changing_requests=true` after confirming the target. The JTL is
parsed strictly; zero samples, failed samples, a corrupt JTL, a timeout, or a
non-zero exit code all yield `ok=false`.

This is still a **real request** to the target — only the count is bounded.
Run it only against systems you are authorized to test; set
`JMETER_MCP_ALLOWED_HOSTS` to reduce the risk of picking the wrong host when
creating plans.
