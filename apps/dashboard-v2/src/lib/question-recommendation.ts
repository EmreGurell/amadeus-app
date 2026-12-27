import type { Question } from "@amadeus/chat-core/question";

// The model marks the option it recommends by ending its label with "(Önerilen)" (or "(Recommended)"). A question
// with one single-select question whose first option carries the mark is drawn as a recommendation card.

const MARKS = new Set(["önerilen", "recommended"]);
const MARK = /\s*\(([^()]*)\)\s*$/;

/** The label without its recommendation mark, or null when the label has none. */
export function stripRecommendationMark(label: string): string | null {
  const match = MARK.exec(label);
  if (!match) return null;
  const inner = match[1]!.trim();
  // Turkish casing first ("ÖNERİLEN" lowercases to "önerilen" only under tr), then the default for "RECOMMENDED".
  if (!MARKS.has(inner.toLocaleLowerCase("tr-TR")) && !MARKS.has(inner.toLowerCase())) return null;
  return label.slice(0, match.index).trim();
}

/** Whether the questions are one single-select question whose first option is marked as recommended. */
export function recommendedQuestion(questions: Question[]): Question | null {
  if (questions.length !== 1) return null;
  const question = questions[0]!;
  if (question.multiSelect || question.options.length === 0) return null;
  const shown = stripRecommendationMark(question.options[0]!.label);
  return shown ? question : null;
}
