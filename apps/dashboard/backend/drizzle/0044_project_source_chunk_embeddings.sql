CREATE TABLE `project_source_chunk_embeddings` (
	`chunk_id` integer NOT NULL,
	`model_key` text NOT NULL,
	`dim` integer NOT NULL,
	`vector` blob NOT NULL,
	`created_at` integer NOT NULL,
	PRIMARY KEY(`chunk_id`, `model_key`),
	FOREIGN KEY (`chunk_id`) REFERENCES `project_source_chunks`(`id`) ON UPDATE no action ON DELETE cascade
);
--> statement-breakpoint
CREATE INDEX `project_source_embeddings_model_idx` ON `project_source_chunk_embeddings` (`model_key`);
--> statement-breakpoint
-- All chunk removal paths (including rollback) share this transactional cleanup,
-- even on existing connections that do not enable SQLite foreign_keys.
CREATE TRIGGER project_source_chunk_embeddings_delete AFTER DELETE ON project_source_chunks BEGIN
  DELETE FROM project_source_chunk_embeddings WHERE chunk_id = old.id;
END;
