import { createRequire } from 'node:module';
import { Logger } from '@nestjs/common';

const MAX_FILE_TEXT_BYTES = 2 * 1024 * 1024;
const UNSUPPORTED_FORMAT_ERROR = 'Desteklenmeyen biçim';
const TOO_LARGE_TEXT_ERROR = 'Metin çok büyük';
const PDF_NO_TEXT_ERROR = 'PDF içinde metin bulunamadı';
const PDF_READ_ERROR = 'PDF okunamadı';
const ALLOWED_TEXT_EXTENSIONS = new Set([
  'md',
  'markdown',
  'txt',
  'csv',
  'json',
  'yaml',
  'yml',
  'toml',
  'xml',
  'html',
  'css',
  'sql',
  'sh',
  'ts',
  'tsx',
  'js',
  'jsx',
  'go',
  'py',
  'rs',
  'java',
  'kt',
  'swift',
  'dart',
]);

const loadModule = createRequire(__filename);

interface PdfExtractionModule {
  getDocumentProxy(data: Uint8Array): Promise<unknown>;
  extractText(
    data: unknown,
    options: { mergePages: false },
  ): Promise<{ text: string | string[] }>;
}

interface PdfDocumentHandle {
  loadingTask?: { destroy?: () => Promise<void> | void };
}

export type ExtractTextResult =
  { ok: true; text: string } | { ok: false; error: string };

export interface ExtractTextInput {
  name: string;
  bytes: Uint8Array;
}

function fileExtension(name: string): string {
  const basename = name.split(/[\\/]/u).at(-1) ?? '';
  const dot = basename.lastIndexOf('.');
  return dot <= 0 ? '' : basename.slice(dot + 1).toLowerCase();
}

function decodeText(bytes: Uint8Array): string | null {
  if (bytes.includes(0)) return null;
  try {
    const decoded = new TextDecoder('utf-8', {
      fatal: true,
      ignoreBOM: true,
    }).decode(bytes);
    return decoded.replace(/^\uFEFF/u, '').replace(/\r\n/gu, '\n');
  } catch {
    return null;
  }
}

async function extractPdf(bytes: Uint8Array): Promise<ExtractTextResult> {
  let document: unknown;
  try {
    const { getDocumentProxy, extractText } = loadModule(
      'unpdf',
    ) as PdfExtractionModule;
    document = await getDocumentProxy(new Uint8Array(bytes));
    const result = await extractText(document, { mergePages: false });
    const pages = Array.isArray(result.text) ? result.text : [result.text];
    if (!pages.some((page) => page.trim().length > 0)) {
      return { ok: false, error: PDF_NO_TEXT_ERROR };
    }
    return { ok: true, text: pages.map((page) => page.trim()).join('\n\n') };
  } catch (error) {
    // The upload's file name is user data (it can carry a client or person
    // name), so only the error's kind and a short library message are logged.
    const kind = error instanceof Error ? error.name : 'UnknownError';
    const detail = (
      error instanceof Error ? error.message : String(error)
    ).slice(0, 200);
    Logger.warn(
      `PDF extraction failed (${kind}): ${detail}`,
      'ProjectSourcesExtraction',
    );
    return { ok: false, error: PDF_READ_ERROR };
  } finally {
    // unpdf does not finalize a document that the caller created.
    try {
      await (
        document as PdfDocumentHandle | undefined
      )?.loadingTask?.destroy?.();
    } catch {
      // Cleanup failure must not turn a finished extraction into an error.
    }
  }
}

export async function extractText({
  name,
  bytes,
}: ExtractTextInput): Promise<ExtractTextResult> {
  const extension = fileExtension(name);
  if (extension === 'pdf') {
    const result = await extractPdf(bytes);
    if (!result.ok) return result;
    return Buffer.byteLength(result.text, 'utf8') > MAX_FILE_TEXT_BYTES
      ? { ok: false, error: TOO_LARGE_TEXT_ERROR }
      : result;
  }

  if (!ALLOWED_TEXT_EXTENSIONS.has(extension)) {
    return { ok: false, error: UNSUPPORTED_FORMAT_ERROR };
  }
  const text = decodeText(bytes);
  if (text === null) return { ok: false, error: UNSUPPORTED_FORMAT_ERROR };
  if (Buffer.byteLength(text, 'utf8') > MAX_FILE_TEXT_BYTES) {
    return { ok: false, error: TOO_LARGE_TEXT_ERROR };
  }
  return { ok: true, text };
}
