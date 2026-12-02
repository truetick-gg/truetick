// NetworkBadge shows, on a backend server that belongs to a network, how players
// reach it. A private backend does not resolve on its own public hostname
// (server-networks phase 1b): players join through the network's proxy. A public
// member still resolves directly. The platform renders this backend's Velocity
// forwarding config itself, so the owner has nothing to write by hand — but it
// is written on the backend's own next start (design spec §4.1), not when it is
// attached, so a backend attached while running still needs one restart. The
// badge says neither: the wiring state that DOES track it per server lives on
// the proxy's Network tab (NetworkManager), which has the timestamps to say it
// honestly.
export function NetworkBadge({ private_, proxyHostname }: { private_: boolean; proxyHostname?: string }) {
  const via = proxyHostname ? ` · players join via ${proxyHostname}` : "";
  return (
    <span className="chip fs-xs"
      title={private_ ? "This backend does not accept direct joins; it is reachable only through its network proxy." : "This backend is part of a network and also accepts direct joins."}>
      {private_ ? `In a network · private${via}` : "In a network · public"}
    </span>
  );
}
