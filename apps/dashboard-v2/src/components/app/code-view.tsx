import { useMemo } from "react";
import CodeBlock from "@/components/beautiful-ui/code-block";
import { BeautifulUI } from "@/components/beautiful-ui/scope";
import { parseUnifiedDiff } from "@/lib/diff-rows";
import { splitLines } from "@/lib/text-lines";

// The review page's diffs, drawn with the Beautiful UI code block. Each block carries its own `.bui`
// scope, so the panels around it stay in the app theme.

const CARD = "max-w-none";

/** A plain listing (no grammar loaded for it), with truncation notices after the numbered lines. */
function PlainCode({ filename, lines, notices, copyValue }: {
  filename: string; lines: string[]; notices?: string[]; copyValue?: string;
}) {
  return <BeautifulUI>
    <CodeBlock variant="Code" filename={filename} lines={lines} notices={notices} code={copyValue}
      highlight={false} className={CARD} bodyClassName="max-h-64 overflow-auto" />
  </BeautifulUI>;
}

/** A git unified diff, one block per file with its line numbers; other text is shown as a plain listing. */
export function UnifiedDiffView({ text }: { text: string }) {
  const files = useMemo(() => parseUnifiedDiff(text), [text]);
  if (files.length === 0) {
    return <PlainCode filename="Diff" lines={splitLines(text)} copyValue={text} />;
  }
  return <div className="space-y-3">
    {files.map((file, index) => <BeautifulUI key={`${file.path}-${index}`}>
      <CodeBlock variant="Diff" filename={file.path} diff={file.rows} stats={{ add: file.add, del: file.del }}
        code={file.text} highlight={false} className={CARD} bodyClassName="max-h-96 overflow-auto" />
    </BeautifulUI>)}
  </div>;
}
