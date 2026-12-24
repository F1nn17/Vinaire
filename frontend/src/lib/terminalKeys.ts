// xterm turns Ctrl+V into the control character ^V and cancels the key, so the
// browser never pastes. These keys are left to the browser instead: its paste
// event reaches xterm's own textarea, which sends the text (bracketed when the
// shell asks for it). The physical key is compared, not the letter, so a Russian
// (or any other) keyboard layout pastes too. AltGr arrives as Ctrl+Alt - not paste.
export function isPasteShortcut(e: {
  code: string;
  ctrlKey: boolean;
  metaKey: boolean;
  altKey: boolean;
}): boolean {
  return e.code === "KeyV" && (e.ctrlKey || e.metaKey) && !e.altKey;
}

// A terminal takes Tab for the shell, so a keyboard user needs another way out (WCAG 2.1.2, no
// keyboard trap): Ctrl+M, as in VS Code. In a shell it is only a second name for Enter.
export function isLeaveShortcut(e: {
  code: string;
  ctrlKey: boolean;
  metaKey: boolean;
  altKey: boolean;
  shiftKey: boolean;
}): boolean {
  return (
    e.code === "KeyM" && e.ctrlKey && !e.metaKey && !e.altKey && !e.shiftKey
  );
}
