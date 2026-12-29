-- name: ListSkillGroupProjects :many
SELECT psg.group_id, p.key AS project_key, p.name AS project_name
FROM core.project_skill_groups psg
JOIN work.projects p ON p.id = psg.project_id
WHERE psg.group_id <> 'global'
ORDER BY psg.group_id ASC, p.key ASC;
