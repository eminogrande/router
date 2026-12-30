import assert from "node:assert/strict";
import * as fs from "node:fs";
import * as path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const SKILLS_DIR = path.join(path.dirname(fileURLToPath(import.meta.url)), "..", "skills");
const ATTRIBUTION = /Adapted from Workweave Inc\.'s Apache-2.0 pi-router; modified for 402 Router\./;

function skillFiles(): string[] {
	return fs
		.readdirSync(SKILLS_DIR, { withFileTypes: true })
		.filter((entry) => entry.isDirectory())
		.map((entry) => path.join(SKILLS_DIR, entry.name, "SKILL.md"))
		.filter((file) => fs.existsSync(file))
		.sort();
}

test("every packaged skill declares valid frontmatter first, then keeps its attribution", () => {
	const files = skillFiles();
	assert.ok(files.length >= 2, `expected the packaged skills, found ${files.length}`);
	for (const file of files) {
		const rel = path.relative(SKILLS_DIR, file);
		const text = fs.readFileSync(file, "utf8");
		// Pi's frontmatter parser requires the opening delimiter on line 1.
		assert.ok(text.startsWith("---\n"), `${rel}: must start with '---\\n'`);
		const end = text.indexOf("\n---", 4);
		assert.ok(end > 0, `${rel}: frontmatter is not closed`);
		const frontmatter = text.slice(4, end);
		const name = /^name:[ \t]*(\S.*)$/m.exec(frontmatter);
		const description = /^description:[ \t]*(\S.*)$/m.exec(frontmatter);
		assert.ok(name, `${rel}: frontmatter has no name`);
		assert.ok(description, `${rel}: frontmatter has no description`);
		assert.match(name![1]!, /\S/, `${rel}: name is empty`);
		assert.match(description![1]!, /\S/, `${rel}: description is empty`);
		assert.match(text, ATTRIBUTION, `${rel}: Apache-2.0 attribution comment is missing`);
	}
});
