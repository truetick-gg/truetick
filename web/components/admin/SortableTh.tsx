export function SortableTh({
  label, sortKey, activeKey, dir, onSort,
}: { label: string; sortKey: string; activeKey: string; dir: "asc" | "desc"; onSort: (key: string) => void }) {
  const active = activeKey === sortKey;
  return (
    <th
      style={{ padding: "6px 8px", fontWeight: 500, cursor: "pointer", userSelect: "none" }}
      onClick={() => onSort(sortKey)}
      aria-sort={active ? (dir === "asc" ? "ascending" : "descending") : "none"}
    >
      {label}{active ? (dir === "asc" ? " ▲" : " ▼") : ""}
    </th>
  );
}
