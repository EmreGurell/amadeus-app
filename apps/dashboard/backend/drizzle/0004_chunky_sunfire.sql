CREATE TABLE `account_skill_installs` (
	`account_id` text NOT NULL,
	`skill_id` text NOT NULL,
	`plugin_id` text NOT NULL,
	`ref_count` integer DEFAULT 0 NOT NULL,
	PRIMARY KEY(`account_id`, `skill_id`)
);
--> statement-breakpoint
CREATE TABLE `agent_skills` (
	`agent_id` text NOT NULL,
	`skill_id` text NOT NULL,
	PRIMARY KEY(`agent_id`, `skill_id`)
);
--> statement-breakpoint
CREATE TABLE `skills` (
	`id` text PRIMARY KEY NOT NULL,
	`name` text NOT NULL,
	`description` text NOT NULL,
	`type` text NOT NULL,
	`source` text NOT NULL,
	`repo_url` text,
	`ref` text,
	`tags` text DEFAULT '[]' NOT NULL,
	`content` text,
	`connection` text,
	`gateway_synced` integer DEFAULT false NOT NULL,
	`cleanup_failed` integer DEFAULT false NOT NULL,
	`created_at` integer NOT NULL,
	`updated_at` integer NOT NULL
);
