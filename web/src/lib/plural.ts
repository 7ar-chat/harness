/** A count with its noun: "1 step", "2 steps", "0 files", plural(3, "entry", "entries"). */
export function plural(n: number, one: string, many = `${one}s`): string {
  return `${n} ${n === 1 ? one : many}`;
}
