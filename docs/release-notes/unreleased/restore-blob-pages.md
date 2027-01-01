### Restore reads blob references in pages

If you implement `backup.PortableStager`, change the expected input of
`StagePortable` from `backup.Summary` to `backup.StageWant`. The
`Want` field of `backup.RestoreStageInput` also takes this type.

Call `backup.WantOf(summary)` to convert an existing summary. Read the
metadata from `want.Summary`. Its `Blobs` slice is empty. Use
`want.Blobs.Count()` for the total and `want.Blobs.Visit` to read the
references in key order.
