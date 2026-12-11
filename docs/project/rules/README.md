# Rule sets

Rules that do not fit inside one module and must hold in several places at once: pricing
logic, data protection duties, billing, permission limits.

**Rules that stay inside one module do not come here**; they are that module's invariants,
in its [module file](../modules/README.md). The test for a rule set: it can be broken in two
modules that do not know about each other.

Every rule carries an ID with its file's slug (`R-BILLING-01`), and code, flows and the
[change gate](../change-gate.md) cite it by that ID. In an active rule set every rule names
the test that fails when it breaks.

To add a rule set, start from [_RULESET.md](./_RULESET.md).

## List

<<One line per rule set: a link to its file, then what it binds.>>
