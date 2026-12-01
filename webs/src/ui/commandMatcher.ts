export interface CommandMatchable {
  id: string;
  label: string;
  group?: string;
  hint?: string;
  keywords?: string;
  badge?: string;
}

function fuzzySubsequence(needle: string, haystack: string): boolean {
  if (!needle) return true;
  let at = 0;
  for (const ch of haystack) {
    if (ch === needle[at]) {
      at++;
      if (at === needle.length) return true;
    }
  }
  return false;
}

function scoreToken(token: string, item: CommandMatchable): number {
  const label = item.label.toLocaleLowerCase();
  const keywords = (item.keywords || "").toLocaleLowerCase();
  const hint = (item.hint || "").toLocaleLowerCase();
  const group = (item.group || "").toLocaleLowerCase();
  const badge = (item.badge || "").toLocaleLowerCase();

  if (label === token) return 150;
  if (label.startsWith(token)) return 120;
  if (label.includes(token)) return 85;
  if (keywords.includes(token)) return 55;
  if (hint.includes(token)) return 40;
  if (group.includes(token) || badge.includes(token)) return 30;

  const combined = `${label} ${keywords} ${hint} ${group} ${badge}`;
  if (fuzzySubsequence(token, combined)) return 15;
  return 0;
}

/**
 * Multi-token ranked filter for CommandPalette.
 * Empty query preserves curated order; non-empty query requires every whitespace-separated
 * token to match (substring or ordered subsequence) and ranks stronger hits first.
 */
export function filterCommands<T extends CommandMatchable>(
  items: readonly T[],
  rawQuery: string
): T[] {
  const trimmed = rawQuery.trim().toLocaleLowerCase();
  if (!trimmed) return items.slice();

  const tokens = trimmed.split(/\s+/).filter(Boolean);
  const scored: { item: T; score: number; index: number }[] = [];

  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    let total = 0;
    let matchedAll = true;
    for (const token of tokens) {
      const s = scoreToken(token, item);
      if (s <= 0) {
        matchedAll = false;
        break;
      }
      total += s;
    }
    if (matchedAll) {
      scored.push({ item, score: total, index: i });
    }
  }

  scored.sort((a, b) => b.score - a.score || a.index - b.index);
  return scored.map((entry) => entry.item);
}
