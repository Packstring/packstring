export const gib = (mib: number) => (mib / 1024).toFixed(1);

export const gb = (bytes: number) => (bytes / 1e9).toFixed(2);

export function formatBytes(bytes: number) {
  if (bytes < 1048576) return `${bytes.toLocaleString()} B`;
  const units = ['MiB', 'GiB', 'TiB'];
  let n = bytes / 1048576;
  let i = 0;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return `${n.toFixed(i ? 1 : 0)} ${units[i]}`;
}
