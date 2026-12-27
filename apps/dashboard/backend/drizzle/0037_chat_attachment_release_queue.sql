CREATE TABLE `chat_attachment_release_queue` (
	`id` text PRIMARY KEY NOT NULL,
	`queued_at` integer NOT NULL
);
--> statement-breakpoint
CREATE INDEX `chat_attachment_release_queue_queued_at_idx` ON `chat_attachment_release_queue` (`queued_at`);