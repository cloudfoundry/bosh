require 'db_spec_helper'

module Bosh::Director
  describe '20261217120000_add_agent_features_to_stemcells.rb' do
    subject(:migration) { '20261217120000_add_agent_features_to_stemcells.rb' }
    let(:db) { DBSpecHelper.db }

    before do
      DBSpecHelper.migrate_all_before(subject)
      db[:stemcells] << { id: 1, name: 'fake-stemcell', version: '1', cid: 'fake-cid', sha1: 'fake-sha1' }

      DBSpecHelper.migrate(subject)
    end

    it 'adds a nullable agent_features_json column to stemcells' do
      expect(db[:stemcells].columns).to include(:agent_features_json)
      expect(db.schema(:stemcells).to_h.fetch(:agent_features_json)).to include(allow_null: true)
    end

    it 'leaves existing stemcells without agent features' do
      expect(db[:stemcells].where(id: 1).first[:agent_features_json]).to be_nil
    end
  end
end
