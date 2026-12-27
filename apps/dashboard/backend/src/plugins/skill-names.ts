// Skill names compare the way the chat's "/name" token does.
export const nameToken = (name: string) =>
  name.trim().replace(/\s+/g, '-').toLocaleLowerCase('tr-TR');

// The name a new skill gets: its own, or prefixed with the plugin's when taken.
export function claimName(
  taken: Set<string>,
  pluginName: string,
  itemName: string,
): string {
  let name = taken.has(nameToken(itemName))
    ? `${pluginName}:${itemName}`
    : itemName;
  for (let n = 2; taken.has(nameToken(name)); n++)
    name = `${pluginName}:${itemName}-${n}`;
  taken.add(nameToken(name));
  return name;
}
