---
title: Filegate
section: Start
order: 10
description: Serve one existing Linux directory over HTTP.
---

# Filegate

Filegate lets a trusted backend browse and manage a Linux directory. Each request
reads the filesystem. Changes made by another process or through an NFS export
appear as soon as the local filesystem sees them.

These pages describe the **v8 development branch**. [Moving from v7](/docs/en/upgrade)
requires a new configuration and matching clients.

- [Start a read-only daemon](/docs/en/getting-started) and [list files](/docs/en/browsing).
- [Provision private and shared directories](/docs/en/permissions).
- [Transfer large files directly](/docs/en/uploads-downloads) or [manage entries](/docs/en/transfers).
- Integrate with [TypeScript](/docs/en/ts-sdk), [Go](/docs/en/go-sdk) or the [HTTP API](/docs/en/http-api).

Your application controls login, authorization and presentation. A path can refer
to different files over time. Keep backups and any history you need separately.
