-- Projects, tasks, tokens and members each belong to one workspace. Everything from before goes
-- into "default", the only one a self-hosted server needs.
CREATE TABLE workspaces (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    slug text NOT NULL UNIQUE,
    name text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO workspaces (slug, name) VALUES ('default', 'Default');

ALTER TABLE projects ADD workspace_id bigint REFERENCES workspaces (id);
ALTER TABLE tasks ADD workspace_id bigint;
ALTER TABLE tokens ADD workspace_id bigint REFERENCES workspaces (id);
ALTER TABLE sessions ADD workspace_id bigint;
UPDATE projects SET workspace_id = (SELECT id FROM workspaces);
UPDATE tasks SET workspace_id = (SELECT id FROM workspaces);
UPDATE tokens SET workspace_id = (SELECT id FROM workspaces);
UPDATE sessions SET workspace_id = (SELECT id FROM workspaces);

-- Two workspaces can both have a project WEM.
ALTER TABLE tasks DROP CONSTRAINT tasks_project_fkey, DROP CONSTRAINT tasks_project_number_key;
DROP INDEX tasks_status;
ALTER TABLE projects DROP CONSTRAINT projects_pkey, ADD PRIMARY KEY (workspace_id, key);
ALTER TABLE tasks
    ALTER workspace_id SET NOT NULL,
    ADD FOREIGN KEY (workspace_id, project) REFERENCES projects (workspace_id, key),
    ADD UNIQUE (workspace_id, project, number);
CREATE INDEX tasks_status ON tasks (workspace_id, project, status);

ALTER TABLE tokens ALTER workspace_id SET NOT NULL;
DROP INDEX tokens_active_name;
CREATE UNIQUE INDEX tokens_active_name ON tokens (workspace_id, name) WHERE revoked_at IS NULL;

-- A user is an email address. Their name is per workspace.
CREATE TABLE members (
    workspace_id bigint NOT NULL REFERENCES workspaces (id),
    user_id bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, user_id),
    UNIQUE (workspace_id, name)
);
CREATE INDEX members_user ON members (user_id);
INSERT INTO members (workspace_id, user_id, name, created_at)
    SELECT workspaces.id, users.id, users.name, users.created_at FROM users, workspaces;
ALTER TABLE users DROP COLUMN name;

-- The workspace a session is looking at. Leaving a workspace ends the sessions in it.
ALTER TABLE sessions
    ALTER workspace_id SET NOT NULL,
    ADD FOREIGN KEY (workspace_id, user_id) REFERENCES members (workspace_id, user_id) ON DELETE CASCADE;
