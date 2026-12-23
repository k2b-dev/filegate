---
title: Move from v7
section: Operate
order: 40
description: Replace the multi-root service and prepare a consistent rollback.
---

# Move from v7

Plan a coordinated cutover. The new Go module ends in `/v8`. The HTTP prefix
remains `/v1`. Existing root routes, SDKs and signed URLs are incompatible.

1. Inventory clients, exports, active transfers and required history. Finish
   old sessions or discard them deliberately. Pause writes through all paths,
   including NFS. Stop the old service.
2. Save a consistent copy of the data, private `.filegate` trees, external
   Pebble state, configuration, service overrides, credentials and old binary.
   Preserve ACLs and xattrs. Verify that you can restore this set.
3. Choose one directory. Check its mount and service permissions. Prepare
   [the new configuration](/docs/en/configuration) and a fresh token. Discard
   outstanding links. Keep the old state separate. Filegate does not import,
   clean or rebuild it. Existing Filegate xattrs are ignored. Replacing a
   file creates a new inode and does not preserve arbitrary xattrs.
4. Switch clients to relative paths. Replace stable IDs and revision checks
   in your application. Remove dependencies on indexed or fuzzy search,
   history, restore, thumbnails, ZIP, session segments and transfer receipts.
   Use [direct links or tus](/docs/en/uploads-downloads) for new transfers.
5. Validate as the service account. Start on test data first. Verify status,
   reads, denied access, group inheritance and an entire upload through the
   actual proxy. Switch traffic only after these checks pass.

For rollback, pause writers again. Account separately for files added, deleted
or changed since cutover. Restore the consistent v7 backup with its matching
binary, clients and configuration. Reconcile later changes explicitly before
allowing writes. Starting v7 over a modified tree can leave history inconsistent.
