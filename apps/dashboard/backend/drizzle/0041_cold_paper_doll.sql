-- Drizzle cannot represent SQLite's FTS5 external-content virtual table or its synchronization triggers.
CREATE TABLE `project_source_chunks` (
	`id` integer PRIMARY KEY AUTOINCREMENT NOT NULL,
	`source_id` integer NOT NULL,
	`seq` integer NOT NULL,
	`text` text NOT NULL,
	`search_text` text NOT NULL
);
--> statement-breakpoint
CREATE UNIQUE INDEX `project_source_chunks_source_seq_unique` ON `project_source_chunks` (`source_id`,`seq`);--> statement-breakpoint
CREATE TABLE `project_sources` (
	`id` integer PRIMARY KEY AUTOINCREMENT NOT NULL,
	`project_id` integer NOT NULL,
	`kind` text NOT NULL,
	`title` text NOT NULL,
	`mime` text,
	`size_bytes` integer NOT NULL,
	`status` text NOT NULL,
	`summary_status` text DEFAULT 'pending' NOT NULL,
	`error` text,
	`summary` text DEFAULT '' NOT NULL,
	`content` text DEFAULT '' NOT NULL,
	`file_path` text,
	`url` text,
	`vault_ref` text,
	`created_at` integer NOT NULL,
	`updated_at` integer NOT NULL,
	FOREIGN KEY (`project_id`) REFERENCES `chat_projects`(`id`) ON UPDATE no action ON DELETE no action
);
--> statement-breakpoint
CREATE INDEX `project_sources_project_id_idx` ON `project_sources` (`project_id`);--> statement-breakpoint
CREATE VIRTUAL TABLE `project_source_fts` USING fts5(
	`search_text`,
	content='project_source_chunks',
	content_rowid='id',
	tokenize='trigram'
);
--> statement-breakpoint
CREATE TRIGGER `project_source_chunks_ai` AFTER INSERT ON `project_source_chunks` BEGIN
	INSERT INTO `project_source_fts` (rowid, `search_text`) VALUES (new.id, new.search_text);
END;
--> statement-breakpoint
CREATE TRIGGER `project_source_chunks_ad` AFTER DELETE ON `project_source_chunks` BEGIN
	INSERT INTO `project_source_fts` (`project_source_fts`, rowid, `search_text`)
	VALUES ('delete', old.id, old.search_text);
END;
--> statement-breakpoint
CREATE TRIGGER `project_source_chunks_au` AFTER UPDATE ON `project_source_chunks` BEGIN
	INSERT INTO `project_source_fts` (`project_source_fts`, rowid, `search_text`)
	VALUES ('delete', old.id, old.search_text);
	INSERT INTO `project_source_fts` (rowid, `search_text`) VALUES (new.id, new.search_text);
END;
