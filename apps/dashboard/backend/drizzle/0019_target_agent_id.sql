ALTER TABLE `tasks` RENAME COLUMN `ceo_agent_id` TO `target_agent_id`;--> statement-breakpoint
ALTER TABLE `tasks` DROP COLUMN `coder_agent_id`;--> statement-breakpoint
ALTER TABLE `tasks` DROP COLUMN `qa_agent_id`;--> statement-breakpoint
ALTER TABLE `rules` RENAME COLUMN `ceo_agent_id` TO `target_agent_id`;--> statement-breakpoint
ALTER TABLE `rules` DROP COLUMN `coder_agent_id`;--> statement-breakpoint
ALTER TABLE `rules` DROP COLUMN `qa_agent_id`;
