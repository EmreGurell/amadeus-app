ALTER TABLE `chat_sessions` ADD `last_activity_at` integer;--> statement-breakpoint
-- chat_messages has no time column, so created_at is the one honest source for every chat, with or without messages.
UPDATE `chat_sessions` SET `last_activity_at` = `created_at`;
