DROP INDEX `project_source_embeddings_model_idx`;--> statement-breakpoint
CREATE INDEX `project_source_embeddings_model_chunk_idx` ON `project_source_chunk_embeddings` (`model_key`,`chunk_id`);--> statement-breakpoint
CREATE INDEX `project_source_chunks_source_id_idx` ON `project_source_chunks` (`source_id`,`id`);