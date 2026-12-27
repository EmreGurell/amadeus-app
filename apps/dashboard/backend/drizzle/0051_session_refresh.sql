ALTER TABLE `user_sessions` ADD `refresh_hash` text;--> statement-breakpoint
ALTER TABLE `user_sessions` ADD `refresh_expires_at` integer;--> statement-breakpoint
ALTER TABLE `user_sessions` ADD `previous_refresh_hash` text;--> statement-breakpoint
ALTER TABLE `user_sessions` ADD `refresh_rotated_at` integer;