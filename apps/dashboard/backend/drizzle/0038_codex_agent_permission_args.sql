UPDATE `agents`
SET
	`extra_args` = (
		SELECT NULLIF(json_group_array(`remaining`.`value`), '[]')
		FROM (
			SELECT `candidate`.`value` AS `value`
			FROM json_each(
				CASE
					WHEN json_valid(`agents`.`extra_args`) THEN `agents`.`extra_args`
					ELSE '[]'
				END
			) AS `candidate`
			WHERE NOT (
				`candidate`.`type` = 'text'
				AND `candidate`.`value` = '--permission-mode'
				AND EXISTS (
					SELECT 1
					FROM json_each(
						CASE
							WHEN json_valid(`agents`.`extra_args`) THEN `agents`.`extra_args`
							ELSE '[]'
						END
					) AS `permission_value`
					WHERE CAST(`permission_value`.`key` AS INTEGER) = CAST(`candidate`.`key` AS INTEGER) + 1
						AND `permission_value`.`type` = 'text'
						AND `permission_value`.`value` IN ('acceptEdits', 'default')
				)
			)
			AND NOT (
				`candidate`.`type` = 'text'
				AND `candidate`.`value` IN ('acceptEdits', 'default')
				AND EXISTS (
					SELECT 1
					FROM json_each(
						CASE
							WHEN json_valid(`agents`.`extra_args`) THEN `agents`.`extra_args`
							ELSE '[]'
						END
					) AS `permission_flag`
					WHERE CAST(`permission_flag`.`key` AS INTEGER) = CAST(`candidate`.`key` AS INTEGER) - 1
						AND `permission_flag`.`type` = 'text'
						AND `permission_flag`.`value` = '--permission-mode'
				)
			)
			ORDER BY CAST(`candidate`.`key` AS INTEGER)
		) AS `remaining`
	),
	`filesystem_access` = CASE
		WHEN `filesystem_access` IS NULL OR TRIM(`filesystem_access`) = '' THEN 'workspace_rw'
		ELSE `filesystem_access`
	END
WHERE `brand` != 'claude'
	AND json_valid(`extra_args`)
	AND json_type(`extra_args`) = 'array'
	AND EXISTS (
		SELECT 1
		FROM json_each(
			CASE
				WHEN json_valid(`agents`.`extra_args`) THEN `agents`.`extra_args`
				ELSE '[]'
			END
		) AS `permission_flag`
		JOIN json_each(
			CASE
				WHEN json_valid(`agents`.`extra_args`) THEN `agents`.`extra_args`
				ELSE '[]'
			END
		) AS `permission_value`
			ON CAST(`permission_value`.`key` AS INTEGER) = CAST(`permission_flag`.`key` AS INTEGER) + 1
		WHERE `permission_flag`.`type` = 'text'
			AND `permission_flag`.`value` = '--permission-mode'
			AND `permission_value`.`type` = 'text'
			AND `permission_value`.`value` IN ('acceptEdits', 'default')
	);
