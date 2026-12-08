# Agent instructions

## Spec-first changes

Every pull request identifies the affected spec or states that the existing requirements still hold. When behavior, interfaces, configuration, or operational guarantees change, update or add the spec and its acceptance criteria before editing application code. For a refactor or a fix that restores specified behavior, cite the existing requirement and explain how you verified it.

- [Sync](specs/001-sync.md)
- [Dashboard](specs/002-dashboard.md)
- [Configuration and release](specs/003-configuration-and-release.md)
- [Notifications](specs/004-notifications.md)

## Feature releases

For each completed feature, prepare the next SemVer release and update the documented image tag. Verify the change on its feature branch, merge into `master`, and push the release tag from that branch's merged commit. Wait for the tagged live acceptance and image build, verify the public image manifest, and publish the GitHub release.
