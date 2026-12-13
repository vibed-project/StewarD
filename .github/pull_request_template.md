## Summary

<!-- What changes and why. Link the issue, ADR or spec section if there is one. -->

## Checklist

- [ ] Conventional commit title (`feat(ledger): ...`)
- [ ] Every commit is signed off (`git commit -s`, see the DCO file)
- [ ] Website docs updated in `docs/` (or: not needed because ...)
- [ ] `spec/` updated in the same commit for any MCP, REST or schema change
- [ ] CHANGELOG updated under "Unreleased" for user-visible changes
- [ ] `make check` and `make test-e2e` pass (`make test-pg` after store or shared-mode changes)
