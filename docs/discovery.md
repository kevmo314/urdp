# Finding a urdp host on the LAN

The Apple TV viewer needs an address before it can contact its first server.
Use Bonjour (DNS-SD over multicast DNS) for this step. A host can answer a
local query without a directory account, an Internet connection or a scan of
every address on the subnet. The browser viewer already starts at a known
URL and has no native Bonjour browser. It stays unchanged.

## Host

Start urdp with `-advertise` on a trusted network. Advertising is off by
default because anyone who can reach an unprotected host can control it.
The flag announces the service on multicast-capable interfaces, which can
include virtual networks. It does not change the HTTP bind or firewall.

After binding HTTP, publish one `_urdp._tcp.local.` instance named after the
first label of the computer name. The SRV port comes from the bound socket,
including when the OS assigns it. TXT contains only `v=1` for the current
HTTP protocol. Never include credentials, window titles or session details.
The responder supplies the address records for each interface. Skip specific
binds, including loopback, since advertising all interface addresses would
misrepresent their reachability. Log advertising errors and keep serving HTTP.

## Viewer

Browse while Add Server is open. Resolve services to numeric addresses so
users don't need to allow additional hostnames with `-hosts`. Prefer IPv4,
then unscoped IPv6. Collapse duplicate endpoints and remove vanished services.
An abrupt shutdown can leave an entry visible until its DNS records expire.

Treat every result as an unverified suggestion. Display both name and endpoint.
Choosing one fills the address and clears the password. Only Save calls the
usual server info endpoint and persists a successful result. Discovery never
updates saved servers or reuses their credentials. Check the address before
entering a password. Bonjour does not authenticate the peer and direct HTTP
does not encrypt credentials. Use a manually configured HTTPS URL when needed.

Saved addresses remain literal. If DHCP changes one, add the host again or
edit the saved address. Use manual entry across routed networks, when local
network access is denied, or when Wi-Fi client isolation blocks multicast.

## Acceptance checks

1. On a trusted LAN start a password-protected host with `-advertise -addr :9000`.
   On a Mac, `dns-sd -B _urdp._tcp local.` should show its instance.
2. Open Add Server on Apple TV. Select the instance under Nearby Servers.
   Check that the address ends in 9000 and any previously typed password clears.
3. Save with the wrong password, then the right one. Only the latter should
   create a saved server. Reopen Add Server and check that editing a saved
   server has no discovery menu.
4. Restart without the flag or bind to 127.0.0.1. After cache expiry the
   service should disappear. Manual entry should still work for reachable hosts.
