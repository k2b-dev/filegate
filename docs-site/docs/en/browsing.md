---
title: Browse a directory
section: Use
order: 10
description: Choose sorted pages, a streaming listing or a bounded name search.
---

# Browse a directory

Use `GET /v1/entries?path=.&sort=name&limit=100` for a page of direct
children. The daemon sorts the bounded result before slicing it. Follow the
optional numeric `next` with `offset` and the same options. Every request
opens the directory again. External changes can duplicate or skip entries
between pages.

The response contains `items`. A node has a relative `path`, `type`, boolean
`directory`, byte `size`, UTC `modified` timestamp, numeric `uid` and `gid`,
and an octal `mode` string. Directory size is zero. No recursive total is
computed. For a name outside UTF-8, `path` is a display label. Send the
unmodified `pathBytes` value alone on later requests. Two display labels can
look identical.

## Start displaying a large directory immediately

Request `GET /v1/entries?path=.&stream=true`. Read one JSON record per line
in filesystem order. Each `entry` contains a node. Only `{"done":true}`
confirms completion. A `failure` record or a disconnected stream means the
listing is incomplete. Close the request to stop enumeration. Streaming
does not support sorting, filtering or pagination. The separate
`stream_entries` limit bounds visits. The write deadline resets on progress.
A renamed or replaced parent can invalidate an enumeration. Request it again
using its current path.

## Find a name

`GET /v1/search?path=projects&q=report` matches a case-insensitive substring
of each base name below `projects`. A nonempty query is required. Search uses
the same page options as entries. Traversal stops at the configured time,
entry, depth or match limit. A page with `incomplete: true` contains only the
observed matches. The `reason` is `limit`, `timeout`, `changed` or `permission`. When present, `skipped` counts
inaccessible, missing or replaced entries and subtrees. A changed or
inaccessible starting directory still fails. Recheck matches before use.
Pagination applies to the observed matches, so even the last page can be
incomplete. Narrow the subtree or adjust [the limits](/docs/en/configuration)
and retry. Never infer absence from an incomplete search.

`GET /v1/capacity` reports total and available filesystem bytes. These values
include effects of other users of the mount.
