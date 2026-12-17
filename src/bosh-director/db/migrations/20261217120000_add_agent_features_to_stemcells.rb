Sequel.migration do
  up do
    alter_table(:stemcells) do
      add_column :agent_features_json, 'text'
    end
  end
  down do
    alter_table(:stemcells) do
      drop_column :agent_features_json
    end
  end
end
