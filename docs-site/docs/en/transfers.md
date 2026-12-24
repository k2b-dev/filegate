---
title: Manage entries
section: Use
order: 30
description: Create, replace, copy, move or remove files under one root.
---

# Manage entries

Use `PUT /v1/content?path=notes.txt` with the bytes as the request body.
New files default to mode `0644` unless the destination directory supplies a
default ACL. The daemon stages and synchronizes the file before renaming it
into place. A concurrent creator wins if the destination already exists.

To authorize replacement of a regular file, add `overwrite=true`. Filegate
retains observed ownership, ordinary permissions and the access ACL. It strips
setuid and setgid. There is no revision check. An external writer can change
the path while a request is running.

For a move, send this JSON to `POST /v1/move`. The parent must exist.

```json
{"path":"notes.txt","target":{"path":"archive/notes.txt"}}
```

`POST /v1/copy` takes the same shape. To copy a directory, add
`"recursive":true`. The copy gets new inodes and destination inheritance.
Neither operation replaces an existing entry. Atomic rename requires one
mount. Cross-device moves fail.

`DELETE /v1/entries?path=archive` removes an empty directory or a single
entry. Add `recursive=true` to remove a subtree. Filegate never traverses a
symlink. A link itself can be moved or removed. The root is immutable.

A recursive copy or removal can stop partway through. The error includes
`completed` when entries have changed. Re-list both paths before deciding
what to do next. There is no automatic rollback. A final directory sync error
reports the number of completed mutations even when durability is uncertain.

A symlink or special file stops recursive copy with HTTP 400. Reserved names
such as `.fg-note` are hidden from listings but stop recursive copy and removal
with HTTP 409. Both operations count entries below the starting directory.
Depth counts directory levels, including the starting directory.

Removal checks observed directory and entry identities before unlinking.
Linux cannot atomically compare the inode and unlink a name. Coordinate
with external writers to prevent a last-moment change to the same name.

Filegate stops a recursive copy on reserved names, detected source replacement
or missing source entries. It also checks the identity of destination directories
before copying children and before reporting success. On a detected replacement,
expect a conflict and inspect both trees. Each copied file is synchronized before publication.
Recursive mutations group directory synchronization and flush outstanding
parents even after a partial error. Concurrent writers can still change content
during a copy. For a consistent snapshot, coordinate with those writers.
