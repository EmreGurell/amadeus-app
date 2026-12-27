ALTER TABLE `chat_projects` ADD `repo_id` integer;
--> statement-breakpoint
CREATE UNIQUE INDEX `chat_projects_repo_id_unique` ON `chat_projects` (`repo_id`);
--> statement-breakpoint
UPDATE `chat_projects`
SET `repo_id` = (
	SELECT `projects`.`id` FROM `projects`
	WHERE lower(`projects`.`name`) = lower(`chat_projects`.`name`)
)
WHERE `chat_projects`.`repo_id` IS NULL
	AND (
		SELECT count(*) FROM `projects`
		WHERE lower(`projects`.`name`) = lower(`chat_projects`.`name`)
	) = 1
	AND (
		SELECT count(*) FROM `chat_projects` AS `same_name`
		WHERE lower(`same_name`.`name`) = lower(`chat_projects`.`name`)
	) = 1
	AND NOT EXISTS (
		SELECT 1 FROM `chat_projects` AS `linked`
		JOIN `projects` ON lower(`projects`.`name`) = lower(`chat_projects`.`name`)
		WHERE `linked`.`repo_id` = `projects`.`id`
	);
--> statement-breakpoint
INSERT INTO `chat_projects` (
	`name`, `icon`, `color`, `instructions`, `created_at`, `updated_at`, `repo_id`
)
SELECT
	`projects`.`name`, 'folder', 'gray', '',
	CAST(strftime('%s', 'now') AS INTEGER),
	CAST(strftime('%s', 'now') AS INTEGER),
	`projects`.`id`
FROM `projects`
WHERE NOT EXISTS (
	SELECT 1 FROM `chat_projects` WHERE `chat_projects`.`repo_id` = `projects`.`id`
);
--> statement-breakpoint
UPDATE `chat_sessions`
SET `chat_project_id` = (
	SELECT `chat_projects`.`id`
	FROM `chat_projects`
	WHERE `chat_projects`.`repo_id` = `chat_sessions`.`project_id`
)
WHERE `chat_sessions`.`project_id` IS NOT NULL
	AND `chat_sessions`.`chat_project_id` IS NULL
	AND `chat_sessions`.`adhoc_workdir` IS NULL
	AND EXISTS (
		SELECT 1 FROM `chat_projects`
		WHERE `chat_projects`.`repo_id` = `chat_sessions`.`project_id`
	);
