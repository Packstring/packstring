/** A thrown error as text for the UI, without the "RuntimeError: " / "Error: "
 * prefix Wails puts on errors coming back from Go. */
export function errText(e: unknown): string {
  return String(e).replace(/^(?:RuntimeError|Error):\s*/, '');
}
