---
title: Provision Linux directories
section: Use
order: 40
description: Create private and shared directories with their final Linux permissions.
---

# Provision Linux directories

Send `POST /v1/directories` with an existing parent. Filegate prepares one
directory privately and verifies its metadata before publication. An existing
entry returns a conflict and keeps its rights.

```json
{"path":"people/ada","ownership":{"uid":1001,"gid":1001,"dirMode":"0700"}}
```

For a shared directory, use setgid and a default ACL. Here members of GID 2000
inherit group access. A child's requested creation mode can restrict access.

```json
{
  "path": "teams/design",
  "ownership": {"uid": 1001, "gid": 2000, "dirMode": "2770"},
  "acl": {"default": {"entries": [
    {"tag": "owner", "permissions": "rwx"},
    {"tag": "owningGroup", "permissions": "rwx"},
    {"tag": "other", "permissions": "---"}
  ]}}
}
```

Use `acl.access` for the directory itself. A complete ACL has owner,
owningGroup and other. Named user or group entries need numeric `id` and a
mask entry. Use three characters such as `rw-`. The mask limits effective
rights for named entries and the group class. Changing mode can change the
mask. Check the returned ACL and node after a change.

For existing entries, use [ownership and ACL endpoints](/docs/en/http-api).
Supply UID and GID together. Use `mode` for files and `dirMode` for directories.
An ownership or ACL update affects only that entry. Changing ownership requires
appropriate Linux privileges. Filesystems without ACL support can still handle
ordinary mode-based operations.

## Execute as a Unix user

The default process runs under its service account. For per-request kernel
checks, an administrator must explicitly enable `execution` and run a privileged
daemon. The trusted backend may then supply a single `X-Filegate-Execution`
header with JSON such as `{"uid":1001,"gid":1001,"groups":[2000]}`.
UID zero is forbidden. Up to 64 supplementary group IDs are accepted.
Never forward identity headers from the browser.

Keep privileged provisioning separate from acting as a user. Use the same
identity when inspecting, renewing, aborting or committing an upload. The
kernel checks current directory permissions again at publication.
