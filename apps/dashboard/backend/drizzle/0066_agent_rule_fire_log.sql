CREATE TABLE `agent_rule_fire_log` (
	`id` integer PRIMARY KEY AUTOINCREMENT NOT NULL,
	`at` integer NOT NULL
);
--> statement-breakpoint
INSERT INTO `agent_rule_fire_log` (`at`)
SELECT `rule_runs`.`fired_at` * 1000 FROM `rule_runs`
INNER JOIN `rules` ON `rules`.`id` = `rule_runs`.`rule_id`
WHERE `rules`.`created_via` = 'agent' AND `rule_runs`.`outcome` = 'created'
	AND `rule_runs`.`fired_at` > CAST(strftime('%s', 'now') AS integer) - 3600;
