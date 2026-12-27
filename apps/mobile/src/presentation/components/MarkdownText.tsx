import Markdown, { createMarkdownIt, parser, type ASTNode, type MarkdownStyleMap, type RenderRules } from '@ronradtke/react-native-markdown-display';
import { memo, useMemo, type ReactNode } from 'react';
import { Linking, ScrollView, StyleSheet, Text, View } from 'react-native';
import { font } from '../font.ts';
import { imagePlaceholder, safeLinkUrl } from '../markdown-model.ts';
import { colors, radius, spacing, typography } from '../theme.ts';

// Chat text is mono 14px (user decision, 1 Nov). Line height 24 is desktop message-parts.tsx:1109 (leading-6).
const base = { color: colors.foreground, fontFamily: font.mono, fontSize: typography.fontSize.base, lineHeight: 24 } as const;
const mono = { fontFamily: font.mono, fontSize: typography.fontSize.sm } as const;

export const markdownStyle = StyleSheet.create({
  body: { ...base },
  paragraph: { marginTop: 0, marginBottom: spacing.sm },
  heading1: { ...base, fontSize: typography.fontSize.xl, fontWeight: typography.fontWeight.semibold, marginTop: spacing.md, marginBottom: spacing.sm },
  heading2: { ...base, fontSize: typography.fontSize.lg, fontWeight: typography.fontWeight.semibold, marginTop: spacing.md, marginBottom: spacing.sm },
  heading3: { ...base, fontWeight: typography.fontWeight.semibold, marginTop: spacing.sm, marginBottom: spacing.xs },
  heading4: { ...base, fontWeight: typography.fontWeight.semibold },
  heading5: { ...base, fontWeight: typography.fontWeight.semibold },
  heading6: { ...base, fontWeight: typography.fontWeight.semibold },
  strong: { fontWeight: 'bold' },
  link: { color: colors.unread, textDecorationLine: 'underline' },
  blockquote: { backgroundColor: 'transparent', borderLeftWidth: 3, borderLeftColor: colors.border, paddingHorizontal: spacing.md, marginVertical: spacing.sm },
  bullet_list: { marginBottom: spacing.sm },
  ordered_list: { marginBottom: spacing.sm },
  code_inline: { ...mono, color: colors.foreground, backgroundColor: colors.secondary, borderWidth: 0, borderRadius: radius.sm, paddingHorizontal: 4 },
  code_block: { ...mono, color: colors.foreground, backgroundColor: colors.pickerInput, borderWidth: 0, borderRadius: radius.lg, padding: spacing.md },
  hr: { backgroundColor: colors.border, height: 1, marginVertical: spacing.md },
  table: { borderWidth: 1, borderColor: colors.border, borderRadius: radius.md, marginBottom: spacing.sm },
  th: { flex: 1, padding: spacing.sm, borderColor: colors.border },
  td: { flex: 1, padding: spacing.sm, borderColor: colors.border },
  tr: { borderBottomWidth: 1, borderColor: colors.border, flexDirection: 'row' },
}) as unknown as MarkdownStyleMap;

const rules: RenderRules = {
  // Selectable so a passage can be copied; the package's own text groups are not.
  textgroup: (node, children) => <Text key={node.key} selectable>{children}</Text>,
  // Plain code block with horizontal scroll; the package's block pulls in a syntax highlighter and icon font.
  fence: (node) => <View key={node.key} style={blockStyles.fence}>
    <ScrollView horizontal showsHorizontalScrollIndicator={false}>
      <Text selectable style={blockStyles.fenceText}>{String(node.content ?? '').replace(/\n$/, '')}</Text>
    </ScrollView>
  </View>,
  image: (node) => <Text key={node.key} style={blockStyles.image}>{imagePlaceholder(node.attributes?.alt)}</Text>,
  blocklink: (node, children) => <View key={node.key}>{children}</View>,
};

const blockStyles = StyleSheet.create({
  fence: { backgroundColor: colors.pickerInput, borderRadius: radius.lg, padding: spacing.md, marginBottom: spacing.sm },
  fenceText: { ...mono, color: colors.foreground },
  image: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base },
});

const openLink = (url: string): boolean => {
  const safe = safeLinkUrl(url);
  if (safe) Linking.openURL(safe).catch(() => {});
  // false: the package's own opener must not run.
  return false;
};

// The package builds fresh view keys on every render, so handing it a whole streaming message remounts the whole
// tree (a code block's horizontal scroll resets with every token). The message is parsed once, as a whole so
// reference links and lists resolve, and each top-level node is rendered by its own memoized component: only a node
// whose content changed (the one still growing) is rebuilt.
const markdownit = createMarkdownIt();

function nodeSignature(node: ASTNode): string {
  return JSON.stringify(node, (key, value) => (key === 'key' ? undefined : value));
}

const MarkdownNode = memo(function MarkdownNode({ node, onLink }: { node: ASTNode; signature: string; onLink?: (url: string) => boolean }) {
  return <Markdown style={markdownStyle} rules={rules} onLinkPress={(url) => (onLink?.(url) ? false : openLink(url))} mergeStyle={false}>{[node]}</Markdown>;
}, (before, after) => before.signature === after.signature && before.onLink === after.onLink);

// An assistant message (or a note) as Markdown. onLink takes a link of its own (true: handled). A fence still open while the reply streams is code up to the end of the text.
export const MarkdownText = memo(function MarkdownText({ text, onLink }: { text: string; onLink?: (url: string) => boolean }) {
  const nodes = useMemo(() => parser(text, (tree) => tree as unknown as ReactNode, markdownit) as unknown as ASTNode[], [text]);
  return <View>{nodes.map((node, index) => <MarkdownNode key={index} node={node} signature={nodeSignature(node)} onLink={onLink} />)}</View>;
});
