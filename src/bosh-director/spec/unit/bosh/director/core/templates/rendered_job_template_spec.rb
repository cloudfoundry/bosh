require 'spec_helper'
require 'bosh/director/core/templates/rendered_file_template'
require 'bosh/director/core/templates/rendered_job_template'

module Bosh::Director::Core::Templates
  describe RenderedJobTemplate do
    describe '#template_hash' do
      let(:unordered_templates) do
        [
          instance_double(
            'Bosh::Director::Core::Templates::RenderedFileTemplate',
            src_filepath: 'foo.erb',
            contents: 'rendered foo erb',
          ),
          instance_double(
            'Bosh::Director::Core::Templates::RenderedFileTemplate',
            src_filepath: 'bar.erb',
            contents: 'rendered bar erb',
          ),
        ]
      end
      subject(:template) { described_class.new('template name', 'monit file', unordered_templates) }

      it 'calculates the sha1 of the rendered erb content and returns hexdigest' do
        fake_digester = double('digester')
        allow(Digest::SHA1).to receive_messages(new: fake_digester)
        expect(fake_digester).to receive(:<<).with('monit file').ordered
        expect(fake_digester).to receive(:<<).with('rendered bar erb').ordered
        expect(fake_digester).to receive(:<<).with('rendered foo erb').ordered
        expect(fake_digester).to receive(:hexdigest).with(no_args).ordered.and_return('the hexdigest')

        expect(template.template_hash).to eq('the hexdigest')
      end

      it 'includes rendered BPM template content in the hash' do
        one = described_class.new('job', nil, [RenderedFileTemplate.new('bpm.yml.erb', 'config/bpm.yml', 'processes: []')])
        two = described_class.new('job', nil, [RenderedFileTemplate.new('bpm.yml.erb', 'config/bpm.yml', 'processes: [changed]')])

        expect(one.template_hash).not_to eq(two.template_hash)
      end

      it 'keeps the monit-only hash unchanged when monit is absent instead of empty' do
        with_empty_monit = described_class.new('job', '', unordered_templates)
        without_monit = described_class.new('job', nil, unordered_templates)

        expect(without_monit.template_hash).to eq(with_empty_monit.template_hash)
      end
    end
  end
end
