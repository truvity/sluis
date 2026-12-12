# Repair or rebuild the index

Bring the search index back in step with the archive when `audit-observe` is behind, wrong or gone, and keep it bounded.

## Before you start

- Check that `audit verify` passes. It reads the archive alone, so it runs during a rebuild.

- The index has no backup. A rebuild costs search, facets and tail while it runs.

- The index is always `settle` behind, two minutes by default. A far larger lag is a fault.

- A catalogue is read from `catalogue/<app>/<version>` unless you pass a file. A missing one fails.

- Every repair is safe over a range already indexed.

## Steps

1. Tell whether the index is behind. With `OTEL_EXPORTER_OTLP_ENDPOINT` set, the indexer emits `audit.observe.index.lag` and `.deferred`. `AuditIndexLagHigh` fires at a p99 above ten minutes.

   ```
   increase(audit_observe_index_deferred_total[15m]) > 0
   ```

   Read the `audit-observe` log and check `/readyz`.

   - `reason=retry`: the archive was unreadable, the database refused a write, or a catalogue is missing. The cursor stays until you fix the cause.

   - `reason=unreadable`: an object does not decode. It is skipped and the log names its key.

   - An object in Glacier Flexible Retrieval or Deep Archive is skipped. `audit_observe_archived_objects_skipped_total` counts it, not `deferred`, and [`AuditIndexSkippedArchived`](respond-to-alerts.md) fires.

2. Read a profile again from the start.

   ```sh
   audit reindex --profile <p> [--tenant <t>] --reset-cursor --database <url>
   ```

   See step 4.

3. Or read a range of ingest days.

   ```sh
   audit reindex --profile <p> --from <day> --to <day> \
       --database <url> --bucket <b> [--catalogue <file>...]
   ```

4. If the index is wrong or gone, drop what is left, recreate the schema and roles, and start `audit-observe`. It reads every profile and tenant from the first key. Start writers once `audit migrate` has run.

   **Note:** observe skips an archived object once. Restore it, then run `audit reindex --from/--to` as in step 3.

   ```sh
   audit migrate --database "$OWNER_URL" --writer audit_writer \
       --observe audit_observe --reader audit_query --purge audit_purge
   ```

5. Bound the index and deduplication table. `audit purge` removes index rows past each profile's retention and identifiers past the deduplication window. `--identifying-after <duration>` also clears actor and subject columns. It has no default.

   ```sh
   audit purge --deployment <file> --database <url> [--dry-run]
   ```

## Verify

The lag histogram falls and a search returns the range.

## Roll back

None. The archive is unaffected.

## Deep Archive records

```sh
# Observe and a reindex skip an archived record. A reindex lists it as archived,
# apart from unreadable ones. The record is safe; only search over it is
# missing. Restore the day range, then repair it as in step 3. Run this once
# per day. Bulk takes up to 48 hours, Standard 12.
aws s3api list-objects-v2 --bucket <b> \
    --prefix records/<profile>/<tenant>/<yyyy>/<mm>/<dd>/ \
    --query 'Contents[?StorageClass==`DEEP_ARCHIVE` || StorageClass==`GLACIER`].Key' --output text |
  tr '\t' '\n' | while read -r key; do
    aws s3api restore-object --bucket <b> --key "$key" \
        --restore-request '{"Days":7,"GlacierJobParameters":{"Tier":"Bulk"}}'
  done

# Ready when Restore reads ongoing-request="false". Reindex before the copy expires.
aws s3api head-object --bucket <b> --key <object>
```

## Retention not extended

The counter `audit.writer.retention.not_extended` means an addendum could not lengthen an earlier lock. The failed `audit.retention.extended` record names the record and why, usually its age or a missing `s3:PutObjectRetention`. Fix the cause, then lengthen the lock by hand.

```sh
aws s3api put-object-retention --bucket <b> --key <object> \
    --retention Mode=COMPLIANCE,RetainUntilDate=<retain_until from the record>
```

## Decided in

[0062 Observe follows the bucket](../../../decisions/0062-observe-follows-the-bucket.md).
