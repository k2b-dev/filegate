---
title: Go client
section: Integrate
order: 20
description: Read files and resume from a seekable source with context cancellation.
---

# Go client

Add the v8 client to your Go module.

```sh
go get github.com/k2b-dev/filegate/v8/sdk/filegate@v8.0.0
```

Import `github.com/k2b-dev/filegate/v8/sdk/filegate` in your backend.

```go
client, err := filegate.New("http://127.0.0.1:8080", token, nil)
if err != nil {
    return err
}
return client.Stream(ctx, ".", func(n filegate.Node) error {
    fmt.Println(n.RawPath(), n.Mode)
    return nil
})
```

Returning an error stops enumeration. The caller closes the body returned by
`Read`. Use `Raw` or `ContentRaw` to inspect error responses directly and close
their bodies too. Pass a custom `*http.Client` to `New` for timeouts or transport
settings. `WithExecution` returns a scoped client.

## Resume a private transfer

Call `CreateUpload` once and retain the ID, source information and authorized
destination. Supply the original `io.ReaderAt` and length. For example, with
an open `*os.File` and its original `os.FileInfo`, check the inode, length and
modification time before resuming.

```go
err := filegate.Resume(ctx, link.URL, file, original.Size(), filegate.TransferOptions{
    ConfirmSource: func(src io.ReaderAt) error {
        current, err := file.Stat()
        if err != nil {
            return err
        }
        if src != file || !os.SameFile(original, current) ||
            original.Size() != current.Size() || !original.ModTime().Equal(current.ModTime()) {
            return errors.New("source changed")
        }
        return nil
    },
    Renew: func(ctx context.Context) (string, error) {
        lease, err := client.Renew(ctx, id, filegate.LeaseOptions{})
        return lease.URL, err
    },
})
```

Reauthorize before renewal and commit. Metadata checks alone cannot prove
byte equality. The helper requires `ConfirmSource` when the first HEAD finds
existing progress. `Progress(sent, confirmed)` distinguishes local reads from
confirmed bytes. Cancel through the context. Options include `HTTP`,
`ChunkSize` (8 MiB), `Timeout` (5 minutes of inactivity) and `RetryDelays`
(1, 2 and 5 seconds). An empty slice disables transport retries. Even with an exhausted budget,
the first 401 allows one renewal per confirmed offset. Each additional
renewal costs a retry, including when a link expires during backoff.
A 401 on the first request with a replacement link stops the helper. Bound the duration of `ReadAt` and `Progress`
yourself. To prevent late callbacks, cancellation waits for any in-flight
source read or callback to return. Local read errors propagate without
retries. A source shorter than the declared size returns `io.ErrUnexpectedEOF`.

A nil result means the bytes have transferred. Only a successful
`client.Commit(ctx, id)` confirms publication. Handle a lost response as
[an uncertain outcome](/docs/en/uploads-downloads).

Use `errors.As` with `*filegate.TransferError` for transfer status,
`Retryable` and `RetryAfter`. Status zero indicates a transport failure.
`*filegate.Error` also carries `RetryAfter` as a duration. Return the original
client error from `Renew` so temporary failures share the bounded retry budget.
Check `Page.Incomplete`, `Reason` and `Skipped` before using search results.
