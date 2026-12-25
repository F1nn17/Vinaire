// A full page load of /login, on purpose: it throws away everything the page holds about the old
// session (SWR's cache, open sockets, typed forms), which a client-side route change would keep.
// signOut="unconfirmed" makes the sign-in page say that no replica confirmed the sign-out.
export function reloadAtLogin(signOut?: "unconfirmed") {
  window.location.href = signOut ? `/login?signout=${signOut}` : "/login";
}
