# jsonqueries

`Documents` and `Policies` declare the models; a policy has a JSON natural key. Payload fields are declared next to them with `expr.JSONFieldOf`; traversal uses typed property, map-key and index steps. Missing paths, SQL NULL and JSON null remain distinct. `Snapshots` is the handwritten row declaration of the `Snapshot` DTO; its kind columns use `database.JSONKind`.
