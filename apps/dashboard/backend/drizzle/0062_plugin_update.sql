ALTER TABLE `plugins` ADD `source_ref` text;--> statement-breakpoint
ALTER TABLE `skills` ADD `needs_reapproval` integer DEFAULT false NOT NULL;