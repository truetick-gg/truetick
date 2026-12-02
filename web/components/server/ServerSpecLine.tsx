// The server's fixed spec on one line, replacing the six .srv-tiles that owned
// the most prominent row of the page (ADR-0072). Four of those tiles — Version,
// Memory, Region, Plan — never change over a server's life, and two of them
// (Players, Memory) restated live figures shown a few dozen pixels lower, so the
// row cost 151px on prod to say less than this line does.
//
// Every part is omitted rather than filled with a placeholder when there is no
// reading behind it: the old Memory tile printed "? MB" for a missing ramMb,
// which reads as a measurement that failed rather than as a field we never got.
export function ServerSpecLine({
  serverType, version, ramMb, region, planLabel, planSub, modpack,
}: {
  serverType: string;
  version?: string;
  ramMb?: number;
  region: string;
  planLabel: string;
  planSub: string;
  /** Pre-formatted "<ref> @ <version> (<platform>)" — only for modpack servers. */
  modpack?: string;
}) {
  const parts: string[] = [];
  parts.push(version ? `${serverType} ${version}` : serverType);
  if (ramMb) parts.push(`${Math.round((ramMb / 1024) * 10) / 10} GB`);
  if (region) parts.push(region);
  parts.push(`${planLabel} · ${planSub}`);
  if (modpack) parts.push(modpack);
  return (
    <p className="srv-spec">
      {parts.map((part, i) => (
        <span key={`${part}-${i}`}>
          {i > 0 ? <span className="ss-sep"> · </span> : null}
          {part}
        </span>
      ))}
      <span className="ss-sep"> · </span>
      {/* Straight to the pane that can actually change any of this, rather than
          a tile that displays it and does nothing when clicked. */}
      <a href="#section-settings">change</a>
    </p>
  );
}
