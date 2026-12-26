Sequel.migration do
  up do
    column_type = adapter_scheme == :mysql2 ? 'longtext' : 'text'

    alter_table(:stemcells) do
      add_column :agent_features_json, column_type
    end
  end
  down do
    alter_table(:stemcells) do
      drop_column :agent_features_json
    end
  end
end
