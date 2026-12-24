// A full page load of /login, on purpose: it throws away everything the page holds about the old
// session (SWR's cache, open sockets, typed forms), which a client-side route change would keep.
export function reloadAtLogin() {
  // eslint-disable-next-line @next/next/no-location-assign-relative-destination
  window.location.href = "/login";
}
